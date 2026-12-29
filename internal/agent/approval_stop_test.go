package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/fakebot"
	"github.com/OpenVibers/OpenVibe.Link/internal/fakenetwork"
	"github.com/OpenVibers/OpenVibe.Link/internal/link"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// TestStopHoldsEveryApprove: while a stop is latched, nothing waiting is let through on this machine (the tray's and
// window's Approve, `openvibe-link approve` and `openvibe-link access approve`), nothing reaches Network, Deny still
// goes, and after Resume the same request is allowed again. The stop pressed after the request arrived counts.
func TestStopHoldsEveryApprove(t *testing.T) {
	bot := fakebot.New()
	t.Cleanup(bot.Close)
	network := fakenetwork.New(bot)
	t.Cleanup(network.Close)
	network.AddCode("HOLDAA11")
	const other = "lnk_01J8Z4M2Q0R7T9YV3K6N8P1W3A"
	network.AddMachine("HOLDBB22", other, "dev_net03")
	start := func(code string) (*Agent, config.Paths) {
		t.Helper()
		creds, err := link.PairNetwork(context.Background(), nil, network.URL(), protocol.LinkPairingRequest{Code: code}, "test")
		if err != nil {
			t.Fatal(err)
		}
		creds.Server = bot.URL()
		creds, err = link.Bind(context.Background(), nil, creds, link.NewTokenSource(creds, nil, "test"), "test")
		if err != nil {
			t.Fatal(err)
		}
		home, err := os.MkdirTemp("", "ovh") // short: unix socket paths are limited to ~100 bytes
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(home) })
		paths := config.HomePaths(home)
		cfg := config.Default()
		cfg.Plugins = nil
		cfg.Video.Source = "off"
		n, err := New(Options{Config: cfg, Paths: paths, Creds: creds, Version: "test", NoShares: true, HeartbeatInterval: 100 * time.Millisecond,
			LinkBackoffMin: 50 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		go func() { _ = n.Run(ctx) }()
		t.Cleanup(cancel)
		if _, err := bot.NextConn(5 * time.Second); err != nil {
			t.Fatal(err)
		}
		return n, paths
	}
	_, ap := start("HOLDAA11")
	b, bp := start("HOLDBB22")
	call := func(paths config.Paths, req localctl.Request) (json.RawMessage, error) {
		t.Helper()
		r, err := localctl.Call(paths.SocketPath(), req, 10*time.Second)
		return r.Data, err
	}
	ask := func() Approval {
		t.Helper()
		raw, err := call(ap, localctl.Request{Cmd: localctl.CmdAccess, ID: "request", Data: json.RawMessage(`{"machine":"` + other + `","scopes":["send"],"duration_seconds":600,"reason":"hold test"}`)})
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Request struct {
				ID string `json:"id"`
			} `json:"request"`
		}
		if json.Unmarshal(raw, &got) != nil || got.Request.ID == "" {
			t.Fatalf("request: %s", raw)
		}
		b.refreshAccessRequests(context.Background())
		for _, a := range b.Approvals() {
			if a.Plugin == "machine-access" && a.CommandID == got.Request.ID {
				return a
			}
		}
		t.Fatal("the request does not wait on the target")
		return Approval{}
	}
	waits := func(a Approval) bool {
		b.refreshAccessRequests(context.Background())
		for _, w := range b.Approvals() {
			if w.CommandID == a.CommandID {
				return true
			}
		}
		return false
	}

	first, second := ask(), ask()
	if _, err := call(bp, localctl.Request{Cmd: localctl.CmdStop}); err != nil {
		t.Fatal(err)
	}
	for _, d := range b.panelState().Running {
		if d.ID == "approval:"+second.ID && d.Detail != "Stopped: deny it here, or answer it on your machines page" {
			t.Fatalf("the window while stopped: %q", d.Detail)
		}
	}
	if _, err := call(bp, localctl.Request{Cmd: localctl.CmdApprove, ID: second.ID}); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("Allow while stopped: %v", err)
	}
	if _, err := call(bp, localctl.Request{Cmd: localctl.CmdAccess, ID: "approve", Data: json.RawMessage(`{"id":"` + second.CommandID + `"}`)}); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("access approve while stopped: %v", err)
	}
	if !waits(second) {
		t.Fatal("a refused Allow still reached Network")
	}
	if _, err := call(bp, localctl.Request{Cmd: localctl.CmdDeny, ID: first.ID}); err != nil {
		t.Fatalf("Deny while stopped: %v", err)
	}
	if waits(first) {
		t.Fatal("Deny while stopped did not reach Network")
	}

	if _, err := call(bp, localctl.Request{Cmd: localctl.CmdResume}); err != nil {
		t.Fatal(err)
	}
	for _, d := range b.panelState().Running {
		if d.ID == "approval:"+second.ID && d.Detail != "Waiting for your approval" {
			t.Fatalf("the window after Resume: %q", d.Detail)
		}
	}
	if _, err := call(bp, localctl.Request{Cmd: localctl.CmdApprove, ID: second.ID}); err != nil {
		t.Fatalf("Allow after Resume: %v", err)
	}
	if waits(second) {
		t.Fatal("Allow after Resume did not reach Network")
	}

	// The owner's remote stop and the computer's own stop (which outlasts the remote clear) hold it the same way.
	third := ask()
	for _, kind := range []string{"remote", "computer"} {
		if _, err := b.latch.SetRemoteWithComputer("the owner stopped it", kind == "computer"); err != nil {
			t.Fatal(err)
		}
		if kind == "computer" {
			if _, err := b.latch.ClearRemote(); err != nil {
				t.Fatal(err)
			}
		}
		if st := b.latch.State(); st.Remote != (kind == "remote") || st.Computer != (kind == "computer") || st.Local {
			t.Fatalf("%s stop: latch %+v", kind, st)
		}
		for _, d := range b.panelState().Running {
			if d.ID == "approval:"+third.ID && d.Detail != "Stopped: deny it here, or answer it on your machines page" {
				t.Fatalf("the window under the %s stop: %q", kind, d.Detail)
			}
		}
		if _, err := call(bp, localctl.Request{Cmd: localctl.CmdApprove, ID: third.ID}); err == nil || !strings.Contains(err.Error(), "stopped") {
			t.Fatalf("Allow under the %s stop: %v", kind, err)
		}
		if _, err := call(bp, localctl.Request{Cmd: localctl.CmdAccess, ID: "approve", Data: json.RawMessage(`{"id":"` + third.CommandID + `"}`)}); err == nil || !strings.Contains(err.Error(), "stopped") {
			t.Fatalf("access approve under the %s stop: %v", kind, err)
		}
		if !waits(third) {
			t.Fatalf("a refused Allow under the %s stop still reached Network", kind)
		}
		if _, err := call(bp, localctl.Request{Cmd: localctl.CmdResume}); err != nil {
			t.Fatal(err)
		}
	}
}
