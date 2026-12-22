package plugins

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

func deskCastFixture() *Plugin {
	p := newPlugin(Spec{Name: "computer"}, slog.New(slog.NewTextHandler(io.Discard, nil)), make(chan Output, 20))
	p.state, p.queue = StateReady, make(chan line, 32)
	return p
}

func beginCastTest(t *testing.T, p *Plugin, id, sid string, ms int) func() Reply {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"action": "start", "sid": sid})
	wait := p.Begin(context.Background(), id, protocol.KindDeskStream, body, ms)
	<-p.queue // the start reached this process's outbound queue
	return wait
}

func castOutput(t *testing.T, p *Plugin, message map[string]any) {
	t.Helper()
	data, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	p.readStdout(strings.NewReader(string(data)+"\n"), make(chan struct{}))
}

func castACK(t *testing.T, p *Plugin, id, sid string) {
	t.Helper()
	data := map[string]any{"capture": map[string]string{"kind": "browser"}}
	if sid != "" {
		data["sid"] = sid
	}
	castOutput(t, p, map[string]any{"op": "ack", "id": id, "data": data})
}

func castEnd(t *testing.T, p *Plugin, sid string) {
	t.Helper()
	castOutput(t, p, map[string]any{"op": "event", "name": "desk_stream_ended", "sid": sid})
}

func TestDeskCastReceiptUsesStdoutOrderBeforeQueuedEvents(t *testing.T) {
	p, sibling := deskCastFixture(), deskCastFixture()
	first := beginCastTest(t, p, "a", "sid-a", 1000)
	early := beginCastTest(t, p, "early", "sid-early", 1000)
	next := beginCastTest(t, p, "b", "sid-b", 1000)
	other := beginCastTest(t, sibling, "c", "sid-b", 1000)
	castACK(t, p, "a", "sid-a")
	castEnd(t, p, "sid-a")
	// The event pump has not taken the End. Even without a subsequent start,
	// the earlier successful reply can no longer install.
	if r := first(); !r.OK || r.DeskCast.Current() {
		t.Fatal("queued End did not retire the earlier ACK")
	}
	castEnd(t, p, "sid-early")
	castACK(t, p, "early", "sid-early")
	if r := early(); !r.OK || r.DeskCast.Current() {
		t.Fatal("End before ACK made a live receipt")
	}
	castACK(t, p, "b", "sid-b")
	castACK(t, sibling, "c", "sid-b")
	b, c := next().DeskCast, other().DeskCast
	if !b.Current() || !c.Current() {
		t.Fatal("a different plugin's cast superseded a live cast")
	}
	castEnd(t, p, "sid-a")
	if !b.Current() {
		t.Fatal("late matching End for the old cast retired a newer one")
	}
	castEnd(t, p, "sid-b")
	if b.Current() || !c.Current() {
		t.Fatal("End was not scoped to the owning plugin process")
	}
}

func TestDeskCastLegacyACKAndScopedTimeout(t *testing.T) {
	oldMin := MinReplyTimeout
	MinReplyTimeout = 10 * time.Millisecond
	t.Cleanup(func() { MinReplyTimeout = oldMin })

	p := deskCastFixture()
	legacy := beginCastTest(t, p, "legacy", "sid-legacy", 1000)
	castACK(t, p, "legacy", "")
	legacyReceipt := legacy().DeskCast
	if !legacyReceipt.Current() {
		t.Fatal("an older plugin's successful ACK without SID still starts the cast")
	}
	late := beginCastTest(t, p, "late", "sid-late", 10)
	if r := late(); r.FaultCode != protocol.FaultPluginTimeout {
		t.Fatalf("timeout returned %+v", r)
	}
	if len(p.queue) != 0 || !legacyReceipt.Current() {
		t.Fatal("a pending timeout sent a broad stop or discarded the other active cast")
	}
	// The exact acknowledged SID can be stopped; the subsequent real cast remains current.
	castACK(t, p, "late", "sid-late")
	select {
	case frame := <-p.queue:
		var out struct {
			Op    string            `json:"op"`
			Kind  string            `json:"kind"`
			Value map[string]string `json:"value"`
		}
		if err := json.Unmarshal(frame.b, &out); err != nil || out.Op != "command" || out.Kind != protocol.KindDeskStream ||
			out.Value["action"] != "stop" || out.Value["sid"] != "sid-late" {
			t.Fatalf("expected only a stop targeted to the timed-out cast: %+v (%v)", out, err)
		}
	default:
		t.Fatal("no scoped cleanup for the confirmed timed-out capture")
	}
	latest := beginCastTest(t, p, "latest", "sid-latest", 1000)
	castACK(t, p, "latest", "sid-latest")
	current := latest().DeskCast
	castEnd(t, p, "sid-late")
	if !current.Current() || legacyReceipt.Current() {
		t.Fatal("late cleanup changed the actual replacement")
	}
	lateLegacy := beginCastTest(t, p, "legacy-late", "sid-never-echoed", 10)
	if r := lateLegacy(); r.FaultCode != protocol.FaultPluginTimeout {
		t.Fatalf("legacy timeout returned %+v", r)
	}
	castACK(t, p, "legacy-late", "")
	if len(p.queue) != 0 {
		t.Fatal("an older plugin was sent an unconfirmed stop")
	}

	// If the waiter chooses its timer after the reply was buffered but a newer
	// ACK already became current, expiring the older waiter cannot queue any stop.
	buffered := beginCastTest(t, p, "buffered", "sid-buffered", 1000)
	oldReq := p.deskStarts["buffered"]
	castACK(t, p, "buffered", "sid-buffered")
	actual := beginCastTest(t, p, "actual", "sid-actual", 1000)
	castACK(t, p, "actual", "sid-actual")
	actualReceipt := actual().DeskCast
	p.abandonDeskStart("buffered", oldReq)
	if len(p.queue) != 0 || !actualReceipt.Current() || buffered().DeskCast.Current() {
		t.Fatal("a timeout on the older buffered ACK interfered with the actual replacement")
	}

	// Other plugin command kinds retain the hardware timeout stop.
	other := p.Begin(context.Background(), "hardware", protocol.KindDrive, nil, 10)
	<-p.queue
	if r := other(); r.FaultCode != protocol.FaultPluginTimeout {
		t.Fatalf("hardware timeout returned %+v", r)
	}
	if frame := string((<-p.queue).b); !strings.Contains(frame, `"op":"stop"`) || !strings.Contains(frame, `"cause":"timeout"`) {
		t.Fatal("the hardware timeout stop was lost")
	}
}

func TestDeskCastBusyQueueDoesNotKillAnotherDesk(t *testing.T) {
	p := deskCastFixture()
	active := beginCastTest(t, p, "active", "sid-active", 1000)
	castACK(t, p, "active", "sid-active")
	current := active().DeskCast
	killed := false
	p.kill = func() { killed = true }
	for i := 0; i < cap(p.queue); i++ {
		p.queue <- line{b: []byte("fixture pending work")}
	}
	body := json.RawMessage(`{"action":"stop","sid":"sid-earlier"}`)
	r := p.Begin(context.Background(), "next-stop", protocol.KindDeskStream, body, 1000)()
	if r.FaultCode != protocol.FaultNotReady || killed || !current.Current() {
		t.Fatal("a busy queue for an old cast's cleanup should not kill the current desk")
	}
}
