//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/fakebot"
	"github.com/OpenVibers/OpenVibe.Link/internal/fakenetwork"
	"github.com/OpenVibers/OpenVibe.Link/internal/link"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/mcp"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/video"
)

// A computer action used from another machine reaches the target's real computer plugin, which refuses any field its
// kind does not read (plan item 13). The level the caller asks for rides beside the data, never inside it: the sending
// Link moves it out (machineUse), and the target moves it out again for a Link from before that still sends it there
// (dispatchRelay). Without either, a relayed fs list to an observe-level machine is refused with "fs does not take level".
func TestComputerRelayLevelNeverReachesThePlugin(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the computer plugin never runs as root")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	root, _ := filepath.Abs("../..")
	bot := fakebot.New()
	t.Cleanup(bot.Close)
	network := fakenetwork.New(bot)
	t.Cleanup(network.Close)
	network.AddCode("RELAYC11")
	const target = "lnk_01J8Z4M2Q0R7T9YV3K6N8P1W2Z"
	network.AddMachine("RELAYC22", target, "dev_net02")
	work := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "readme.txt"), []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if work, err = filepath.EvalSymlinks(work); err != nil {
		t.Fatal(err)
	}
	listWithLevel, _ := json.Marshal(map[string]string{"op": "list", "path": work, "level": "observe"})
	// A browser the plugin finds (never started here), so it offers desks and the desk scope reaches it.
	browser := filepath.Join(t.TempDir(), "chromium")
	if err := os.WriteFile(browser, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := func(code string, computer bool) (*Agent, config.Paths, *fakebot.Conn) {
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
		home, err := os.MkdirTemp("", "ovr")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(home) })
		paths := config.HomePaths(home)
		cfg := config.Default()
		cfg.Plugins = nil
		cfg.Python = py
		if computer {
			cfg.Plugins = []config.PluginConfig{{Name: "computer", Config: map[string]any{"level": "observe", "roots": []string{work}, "timeout_s": 20, "browser_path": browser},
				Env: map[string]string{"PYTHONPATH": filepath.Join(root, "plugins/sdk") + string(os.PathListSeparator) + filepath.Join(root, "plugins/computer")}}}
		}
		cfg.Video.Source = "off"
		n, err := New(Options{Config: cfg, Paths: paths, Creds: creds, Version: "test", NoShares: true, HeartbeatInterval: 100 * time.Millisecond,
			LinkBackoffMin: 50 * time.Millisecond, Log: testLog()})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { _ = n.Run(ctx); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
		conn, err := bot.NextConn(5 * time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if computer {
			if _, err := conn.Expect(protocol.TypeStatus, 20*time.Second, func(m protocol.Message) bool {
				s := m.(protocol.Status)
				return len(s.Drivers) == 1 && s.Drivers[0].State == plugins.StateReady
			}); err != nil {
				t.Fatal(err)
			}
			// The target checks a relayed level against its own, which its plugin reports in telemetry.
			observe := func(m protocol.Message) bool {
				tv, ok := m.(protocol.Telemetry)
				return ok && tv.Sensors["computer_level"] == "observe"
			}
			reported := false
			for _, f := range conn.Frames() {
				reported = reported || observe(f.Msg)
			}
			if !reported {
				if _, err := conn.Expect(protocol.TypeTelemetry, 20*time.Second, observe); err != nil {
					t.Fatal(err)
				}
			}
		}
		return n, paths, conn
	}
	call := func(paths config.Paths, req localctl.Request) (json.RawMessage, error) {
		t.Helper()
		r, err := localctl.Call(paths.SocketPath(), req, 30*time.Second)
		return r.Data, err
	}
	_, ap, aconn := start("RELAYC11", false)
	b, bp, bconn := start("RELAYC22", true)
	request, err := call(ap, localctl.Request{Cmd: localctl.CmdAccess, ID: "request", Data: json.RawMessage(`{"machine":"` + target + `","scopes":["computer","screen"],"duration_seconds":3600,"reason":"relay level"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var requested struct {
		Request struct {
			ID string `json:"id"`
		} `json:"request"`
	}
	if json.Unmarshal(request, &requested) != nil || requested.Request.ID == "" {
		t.Fatalf("request: %s", request)
	}
	b.refreshAccessRequests(context.Background())
	approval := ""
	for _, item := range b.Approvals() {
		if item.Plugin == "machine-access" && item.CommandID == requested.Request.ID {
			approval = item.ID
		}
	}
	if approval == "" {
		t.Fatal("the target Link did not ask its owner")
	}
	if _, err = call(bp, localctl.Request{Cmd: localctl.CmdApprove, ID: approval}); err != nil {
		t.Fatal(err)
	}

	// The current sender: level moves beside the data, and the observe-level target lists its folder.
	use, _ := json.Marshal(map[string]any{"machine": target, "scope": "computer", "action": protocol.KindFS, "data": json.RawMessage(listWithLevel)})
	result, err := call(ap, localctl.Request{Cmd: localctl.CmdMCP, ID: "machine_use", Data: use})
	if err != nil || !strings.Contains(string(result), "readme.txt") {
		t.Fatalf("relayed fs list at observe: %s %v", result, err)
	}
	var sent []relayRequest
	for _, f := range aconn.Frames() {
		if frame, ok := f.Msg.(protocol.RelayFrame); ok && frame.Scope == "computer" {
			var body relayRequest
			if json.Unmarshal(frame.Body, &body) != nil {
				t.Fatalf("relay body: %s", frame.Body)
			}
			sent = append(sent, body)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("%d computer relay frames, want 1", len(sent))
	}
	if sent[0].Level != "observe" || strings.Contains(string(sent[0].Data), "level") {
		t.Fatalf("the level must ride beside the action's data: level %q, data %s", sent[0].Level, sent[0].Data)
	}

	// A sender from before plan item 13 leaves "level" in the data as well: the target takes it out before its plugin.
	session := &machineRelay{ID: "rly_oldsender0001", Peer: fakenetwork.Principal, Claims: access.Claims{ID: "gra_oldsender"}}
	old := relayRequest{ID: access.NewRelayID(), Action: protocol.KindFS, Level: "observe", Data: listWithLevel}
	if immediate, _, err := b.dispatchRelay(session, "computer", old); immediate || err != nil {
		t.Fatalf("dispatch: immediate %v err %v", immediate, err)
	}
	frame, err := bconn.Expect(protocol.TypeRelayFrame, 20*time.Second, func(m protocol.Message) bool {
		return m.(protocol.RelayFrame).Relay == session.ID
	})
	if err != nil {
		t.Fatal(err)
	}
	var reply relayReply
	if json.Unmarshal(frame.Msg.(protocol.RelayFrame).Body, &reply) != nil || reply.ID != old.ID || !reply.OK || !strings.Contains(string(reply.Data), "readme.txt") {
		t.Fatalf("an older sender's relayed fs list at observe: %s", frame.Msg.(protocol.RelayFrame).Body)
	}

	// The desk scope: machine_use_details@4 offered desk a level that nothing checked, and the plugin now refuses
	// any field desk does not read. The target drops it, so a desk command that followed those details still runs
	// (here a status, which reads at every level) instead of failing with "desk does not take level".
	deskSession := &machineRelay{ID: "rly_deskolder0001", Peer: fakenetwork.Principal, Claims: access.Claims{ID: "gra_deskolder"}}
	deskStatus := relayRequest{ID: access.NewRelayID(), Action: protocol.KindDesk, Data: json.RawMessage(`{"action":"status","desk":"private","level":"ask"}`)}
	if immediate, _, err := b.dispatchRelay(deskSession, "desk", deskStatus); immediate || err != nil {
		t.Fatalf("desk dispatch: immediate %v err %v", immediate, err)
	}
	frame, err = bconn.Expect(protocol.TypeRelayFrame, 20*time.Second, func(m protocol.Message) bool {
		return m.(protocol.RelayFrame).Relay == deskSession.ID
	})
	if err != nil {
		t.Fatal(err)
	}
	reply = relayReply{}
	if json.Unmarshal(frame.Msg.(protocol.RelayFrame).Body, &reply) != nil || reply.ID != deskStatus.ID || !reply.OK || !strings.Contains(string(reply.Data), `"running":false`) {
		t.Fatalf("a relayed desk status that carries the level the old details offered: %s", frame.Msg.(protocol.RelayFrame).Body)
	}
	// desk.stream was never offered a level: relayed, a level in it is refused as a direct desk.stream refuses it,
	// not taken out so the same start reaches OpenVibe.Live.
	streamSession := &machineRelay{ID: "rly_deskstream001", Peer: fakenetwork.Principal, Claims: access.Claims{ID: "gra_deskstream"}}
	streamStatus := relayRequest{ID: access.NewRelayID(), Action: protocol.KindDeskStream, Data: json.RawMessage(`{"action":"status","level":"ask"}`)}
	if immediate, _, err := b.dispatchRelay(streamSession, "desk", streamStatus); immediate || err != nil {
		t.Fatalf("desk.stream dispatch: immediate %v err %v", immediate, err)
	}
	frame, err = bconn.Expect(protocol.TypeRelayFrame, 20*time.Second, func(m protocol.Message) bool {
		return m.(protocol.RelayFrame).Relay == streamSession.ID
	})
	if err != nil {
		t.Fatal(err)
	}
	reply = relayReply{}
	if json.Unmarshal(frame.Msg.(protocol.RelayFrame).Body, &reply) != nil || reply.ID != streamStatus.ID || reply.OK || !strings.Contains(reply.Error, "desk.stream does not take level") {
		t.Fatalf("a relayed desk.stream that carries a level: %s", frame.Msg.(protocol.RelayFrame).Body)
	}

	// A screen_stream start that names a desk: an older target would drop the desk and stream its owner's own screen,
	// so the caller's Link asks the target first and sends the start only on its yes. This target says yes (its
	// private desk does not run, so it refuses the start itself); the question is the first screen frame A sent.
	deskStart, _ := json.Marshal(map[string]any{"machine": target, "scope": "screen", "action": protocol.KindScreenStream,
		"data": map[string]any{"action": "start", "desk": "private", "whip_url": "https://live.example/whip", "publish_key": "ork_relay_test_key", "seconds": 30}})
	if result, err := call(ap, localctl.Request{Cmd: localctl.CmdMCP, ID: "machine_use", Data: deskStart}); err == nil {
		t.Fatalf("a stream of a private desk that does not run: %s", result)
	}
	var screenSent []relayRequest
	for _, f := range aconn.Frames() {
		if frame, ok := f.Msg.(protocol.RelayFrame); ok && frame.Scope == "screen" {
			var body relayRequest
			if json.Unmarshal(frame.Body, &body) != nil {
				t.Fatalf("relay body: %s", frame.Body)
			}
			screenSent = append(screenSent, body)
		}
	}
	if len(screenSent) != 2 || string(screenSent[0].Data) != string(screenStreamProbe) || !strings.Contains(string(screenSent[1].Data), `"desk":"private"`) {
		t.Fatalf("screen relay frames %+v, want the question and then the start", screenSent)
	}
	// The MCP process sends that start as machine_use_desk, a name a running Link from before plan item 13 refuses
	// (it would relay the start without the question). This Link runs it as machine_use: the question goes first.
	if result, err := call(ap, localctl.Request{Cmd: localctl.CmdMCP, ID: mcp.MachineUseDesk, Data: deskStart}); err == nil || strings.Contains(err.Error(), "unknown MCP tool") {
		t.Fatalf("machine_use_desk: %s %v", result, err)
	}
	screenSent = nil
	for _, f := range aconn.Frames() {
		if frame, ok := f.Msg.(protocol.RelayFrame); ok && frame.Scope == "screen" {
			var body relayRequest
			if json.Unmarshal(frame.Body, &body) != nil {
				t.Fatalf("relay body: %s", frame.Body)
			}
			screenSent = append(screenSent, body)
		}
	}
	if len(screenSent) != 4 || string(screenSent[2].Data) != string(screenStreamProbe) || !strings.Contains(string(screenSent[3].Data), `"desk":"private"`) {
		t.Fatalf("screen relay frames for machine_use_desk %+v, want the question and then the start", screenSent[2:])
	}
	if st := b.Status().Screen.State; st != video.StateOff {
		t.Fatalf("the target's own screen went live: %q", st)
	}
}
