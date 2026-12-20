package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// A local process writes the same ordered ACK / End / ACK sequence as the
// synchronous computer driver, while the test is free to wake Go waiters in any order.
func TestDeskCastOrderFixture(t *testing.T) {
	if os.Getenv("OPENVIBE_TEST_CAST_ORDER") == "" {
		return
	}
	legacy := os.Getenv("OPENVIBE_TEST_CAST_ORDER") == "legacy"
	in, out := bufio.NewScanner(os.Stdin), json.NewEncoder(os.Stdout)
	var prev string
	for in.Scan() {
		var m struct {
			Op    string            `json:"op"`
			ID    string            `json:"id"`
			Value map[string]string `json:"value"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil {
			continue
		}
		switch m.Op {
		case "hello":
			_ = out.Encode(map[string]any{"op": "describe", "driver": "computer", "protocol": 1, "capabilities": map[string]any{"desk.stream": true}})
			_ = out.Encode(map[string]string{"op": "ready"})
		case "command":
			if m.Value["action"] != "start" {
				continue
			}
			if prev != "" && !legacy {
				_ = out.Encode(map[string]string{"op": "event", "name": "desk_stream_ended", "sid": prev})
			}
			prev = m.Value["sid"]
			data := map[string]any{"capture": map[string]string{"kind": "browser"}}
			if !legacy {
				data["sid"] = prev
			}
			_ = out.Encode(map[string]any{"op": "ack", "id": m.ID, "data": data})
		}
	}
	os.Exit(0)
}

func TestDeskCastPublisherUsesPluginOrder(t *testing.T) {
	for _, mode := range []string{"modern", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			mgr := plugins.NewManager([]plugins.Spec{{Name: "computer", Argv: []string{os.Args[0], "-test.run=^TestDeskCastOrderFixture$"}, Env: []string{"OPENVIBE_TEST_CAST_ORDER=" + mode}}},
				slog.New(slog.NewTextHandler(io.Discard, nil)))
			mgr.Start(ctx)
			defer func() { cancel(); mgr.Wait() }()
			for {
				select {
				case o := <-mgr.Output():
					if o.Kind == plugins.OutState && o.Data["state"] == plugins.StateReady {
						goto ready
					}
				case <-ctx.Done():
					t.Fatal("local cast fixture did not get ready")
				}
			}
		ready:
			n, a := newWatchAgent(t)
			_, b := newWatchAgent(t)
			n.deskStream, n.deskCapture = nil, deskCaptureID{}
			first, latest := deskCaptureID{"computer", "sid-old"}, deskCaptureID{"computer", "sid-new"}
			// Registration order is the reverse of the actual plugin dispatch order.
			rs, rf := n.beginDeskStream(latest), n.beginDeskStream(first)
			p := mgr.Get("computer")
			start := func(id, sid string) func() plugins.Reply {
				m, _ := json.Marshal(map[string]string{"action": "start", "sid": sid})
				return p.Begin(ctx, id, protocol.KindDeskStream, m, 2000)
			}
			waitOld, waitNew := start("a", first.sid), start("b", latest.sid)
			rb, ra := waitNew(), waitOld()
			if !ra.OK || !rb.OK {
				t.Fatal("fixture did not acknowledge both starts")
			}
			matched := mode == "modern"
			if ok, _ := n.finishDeskStreamStart(latest, rs, b, matched, rb.DeskCast); !ok {
				t.Fatal("most recent physical capture did not bind")
			}
			if ok, _ := n.finishDeskStreamStart(first, rf, a, matched, ra.DeskCast); ok {
				t.Fatal("late older waiter replaced the actual current publisher")
			}
			if matched {
				select {
				case end := <-mgr.Output():
					if end.Kind != plugins.OutEvent || end.Data["name"] != "desk_stream_ended" || end.Data["sid"] != first.sid {
						t.Fatalf("wanted the queued End for the old capture: %+v", end)
					}
					n.output(end)
				case <-ctx.Done():
					t.Fatal("old capture End was not queued")
				}
			}
			if n.currentDeskStream() != b {
				t.Fatal("late ACK/End left the replacement without a publisher")
			}
			if matched != (n.deskCapture.sid != "") {
				t.Fatal("legacy compatibility changed the acknowledged SID binding")
			}
		})
	}
}
