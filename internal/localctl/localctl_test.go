package localctl

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestServeCall(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovn") // short path: unix socket paths are limited to ~100 bytes
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "n.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, path, func(r Request) Response {
			if r.Cmd == "partial" {
				return Response{OK: true, Error: "could not save latch"}
			}
			if r.Cmd == "failed" {
				return Response{}
			}
			if r.Cmd == CmdStop {
				return Response{OK: true, Data: []byte(`"stopped"`)}
			}
			return Response{Error: "unknown"}
		})
	}()
	var resp Response
	deadline := time.Now().Add(2 * time.Second)
	for {
		resp, err = Call(path, Request{Cmd: CmdStop}, time.Second)
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || string(resp.Data) != `"stopped"` {
		t.Fatalf("%v %+v", err, resp)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(path)
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("socket mode %o", st.Mode().Perm())
		}
	}
	if _, err := Call(path, Request{Cmd: "nope"}, time.Second); err == nil {
		t.Fatal("unknown accepted")
	}
	for _, cmd := range []string{"partial", "failed"} {
		if _, err := Call(path, Request{Cmd: cmd}, time.Second); err == nil {
			t.Fatalf("%s failure ignored", cmd)
		}
	}
	// A second server refuses to start.
	if err := Serve(context.Background(), path, nil); err == nil {
		t.Fatal("second server started")
	}
	cancel()
	<-done
	if _, err := os.Stat(path); err == nil {
		t.Fatal("socket left behind")
	}
}

// An access request waits on OpenVibe.Network for up to AccessTimeout. The socket keeps it open longer than that, and a
// caller waits longer still, so a valid reply that takes more than the local commands' 5 s still reaches the caller
// (it used to be cut off at 5 s, and `mesh preview` then told a running Link's owner to start Link).
func TestAccessRequestOutlivesNetworksBound(t *testing.T) {
	if d := deadline(CmdAccess); d <= AccessTimeout || d >= AccessCallTimeout {
		t.Fatalf("access deadline %s: want more than %s and less than %s", d, AccessTimeout, AccessCallTimeout)
	}
	if d := deadline(CmdStatus); d != 5*time.Second {
		t.Fatalf("a local command's deadline changed to %s", d)
	}
	if d := deadline(CmdMCP); d != 123*time.Second {
		t.Fatalf("the MCP deadline changed to %s", d)
	}
}
