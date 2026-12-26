package safety

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

func f(v float64) *float64 { return &v }

func TestLatchPersistsAcrossRestart(t *testing.T) {
	p := filepath.Join(t.TempDir(), "latch.json")
	l, err := OpenLatch(p)
	if err != nil || l.State().Stopped() {
		t.Fatalf("fresh latch: %v %+v", err, l.State())
	}
	var seen []LatchState
	l.OnChange(func(s LatchState) { seen = append(seen, s) })
	l.SetRemote("owner pressed stop")
	l2, _ := OpenLatch(p)
	if !l2.State().Remote || l2.State().RemoteReason != "owner pressed stop" {
		t.Fatalf("not persisted: %+v", l2.State())
	}
	l.SetLocal()
	l.ClearRemote()
	if st := l.State(); st.Remote || !st.Local {
		t.Fatalf("estop_clear must not clear the local stop: %+v", st)
	}
	l.Resume()
	if l.State().Stopped() {
		t.Fatal("resume did not clear")
	}
	if len(seen) != 4 {
		t.Fatalf("callbacks %d", len(seen))
	}
}

func TestLocalStopReason(t *testing.T) {
	p := filepath.Join(t.TempDir(), "latch.json")
	l, _ := OpenLatch(p)
	l.SetLocalWith("stop\x07 button\non the robot")
	l.SetLocalWith("second press")
	l2, _ := OpenLatch(p)
	if st := l2.State(); !st.Local || st.LocalReason != "stop  button on the robot" {
		t.Fatalf("reason not cleaned, kept first, or not persisted: %+v", st)
	}
	l.ClearRemote()
	if st := l.State(); !st.Local || st.LocalReason == "" {
		t.Fatalf("a remote clear touched the local stop: %+v", st)
	}
	l.Resume()
	if st := l.State(); st.Local || st.LocalReason != "" {
		t.Fatalf("resume left the reason: %+v", st)
	}
	if got := CleanReason(strings.Repeat("x", 200)); len(got) != 120 {
		t.Fatalf("not capped: %d", len(got))
	}
}

func TestCorruptLatchFailsSafe(t *testing.T) {
	p := filepath.Join(t.TempDir(), "latch.json")
	os.WriteFile(p, []byte("{nope"), 0o600)
	l, err := OpenLatch(p)
	if err == nil || !l.State().Local {
		t.Fatalf("corrupt latch must hold the local stop: %v %+v", err, l.State())
	}
}

func TestReloadSeesCLIWrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "latch.json")
	l, _ := OpenLatch(p)
	if ch, _ := l.Reload(); ch {
		t.Fatal("spurious change")
	}
	if err := WriteLocalFile(p, true); err != nil {
		t.Fatal(err)
	}
	if ch, _ := l.Reload(); !ch || !l.State().Local {
		t.Fatalf("reload missed the stop: %+v", l.State())
	}
	WriteLocalFile(p, false)
	if ch, _ := l.Reload(); !ch || l.State().Stopped() {
		t.Fatalf("reload missed the resume: %+v", l.State())
	}
}

func TestMerge(t *testing.T) {
	l := Merge(protocol.Limits{MaxSpeed: f(0.8), MaxTurn: f(0.5), MaxCommandMS: 600}, f(0.3), nil, 400)
	if l.MaxSpeed != 0.3 || l.MaxTurn != 0.5 || l.MaxCommandMS != 400 {
		t.Fatalf("%+v", l)
	}
	if d := DefaultLimits(); d.MaxSpeed != 1 || d.MaxCommandMS != protocol.DefaultMaxCommandMS {
		t.Fatalf("%+v", d)
	}
}

func TestDeadline(t *testing.T) {
	l := Limits{MaxCommandMS: 500}
	for in, want := range map[int]int{0: 300, -5: 300, 100: 100, 500: 500, 9000: 500} {
		if got := l.Deadline(in); got != want {
			t.Errorf("Deadline(%d)=%d want %d", in, got, want)
		}
	}
}

func TestClamp(t *testing.T) {
	l := Limits{MaxSpeed: 0.5, MaxTurn: 0.25, MaxCommandMS: 1000}
	out, err := l.Clamp("drive", json.RawMessage(`{"throttle":1,"steer":-1,"radius":3}`))
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]float64
	json.Unmarshal(out, &v)
	if v["throttle"] != 0.5 || v["steer"] != -0.25 || v["radius"] != 3 {
		t.Fatalf("%s", out)
	}
	out, _ = l.Clamp("drive", json.RawMessage(`{"x":-9,"y":0.1,"rotation":0.9}`))
	json.Unmarshal(out, &v)
	if v["x"] != -0.5 || v["y"] != 0.1 || v["rotation"] != 0.25 {
		t.Fatalf("%s", out)
	}
	out, _ = l.Clamp("ptz", json.RawMessage(`{"pan":4,"tilt":-0.5}`))
	json.Unmarshal(out, &v)
	if v["pan"] != 1 || v["tilt"] != -0.5 {
		t.Fatalf("%s", out)
	}
	out, _ = l.Clamp("button", json.RawMessage(`{"name":"forward","state":"down"}`))
	var b map[string]any
	json.Unmarshal(out, &b)
	if b["name"] != "forward" || b["state"] != "down" {
		t.Fatalf("%s", out)
	}
	out, _ = l.Clamp("point", json.RawMessage(`{"x":0.25,"y":1}`))
	json.Unmarshal(out, &v)
	if v["x"] != 0.25 || v["y"] != 1 {
		t.Fatalf("%s", out)
	}
	for kind, bad := range map[string]string{
		"drive":    `{"throttle":"fast"}`,
		"ptz":      `{"pan":null}`,
		"actuator": `{"value":1}`,
		"say":      `{}`,
		"button":   `{"state":"down"}`,
		"point":    `{"x":2,"y":0}`,
	} {
		if _, err := l.Clamp(kind, json.RawMessage(bad)); err == nil {
			t.Errorf("%s %s accepted", kind, bad)
		}
	}
	if _, err := l.Clamp("button", json.RawMessage(`{"name":"forward","state":"sideways"}`)); err == nil {
		t.Error("bad button state accepted")
	}
	if _, err := l.Clamp("drive", json.RawMessage(`[1]`)); err == nil {
		t.Error("array accepted")
	}
	if _, err := l.Clamp("halt", nil); err != nil {
		t.Error(err)
	}
}

func TestDedup(t *testing.T) {
	d := NewDedup(2, time.Minute)
	e, seen := d.Begin("a")
	if seen != New {
		t.Fatal("first")
	}
	e2, seen2 := d.Begin("a")
	if seen2 != Repeat || e2 != e {
		t.Fatal("duplicate treated as new")
	}
	d.Complete(e, protocol.Ack{ID: "a"})
	d.Complete(e, protocol.Nack{ID: "a"})
	<-e2.Done()
	if _, ok := e2.Result().(protocol.Ack); !ok {
		t.Fatal("first result not kept")
	}
	d.Begin("b")
	c, _ := d.Begin("c")
	// Capacity forgets a's answer, never its id: a repeat of it is not run again.
	if got, seen := d.Begin("a"); seen != Forgotten || got != nil {
		t.Fatal("capacity not enforced, or a forgotten id treated as new")
	}
	// b and c are still running: neither is forgotten to make room, so a new id is refused.
	if _, seen := d.Begin("d"); seen != Full {
		t.Fatalf("pending entries pushed out or the cache grew past its capacity: %v", seen)
	}
	d.Complete(c, protocol.Ack{ID: "c"})
	last, seen := d.Begin("d")
	if seen != New {
		t.Fatal("no room made by a completed entry")
	}
	d.Complete(last, protocol.Ack{ID: "d"})
	now := time.Now()
	d.now = func() time.Time { return now.Add(2 * time.Minute) }
	if _, seen := d.Begin("d"); seen != Forgotten {
		t.Fatal("ttl not enforced")
	}
}

// A command whose own deadline is still ahead keeps its answer through any flood and past the TTL, so a repeat of it
// gets that answer and is not run again; after its deadline it is forgotten, and a repeat is unknown, never new.
func TestDedupKeepsAnIDUntilItsTimeLimit(t *testing.T) {
	d := NewDedup(2, time.Minute)
	at := time.Now()
	clock := at
	d.now = func() time.Time { return clock }
	e, _ := d.Begin("input")
	d.Hold(e, at.Add(5*time.Minute))
	d.Hold(e, at.Add(time.Second)) // a later, shorter hold never shortens it
	d.Complete(e, protocol.AckData{ID: "input", Data: json.RawMessage(`{"typed":true}`)})
	for i := 0; i < 50; i++ {
		id := strconv.Itoa(i)
		f, seen := d.Begin(id)
		if seen != New {
			t.Fatalf("%s: %v (a held entry must not block the rest)", id, seen)
		}
		d.Complete(f, protocol.Ack{ID: id})
	}
	clock = at.Add(2 * time.Minute) // past the TTL, still inside its deadline
	if got, seen := d.Begin("input"); seen != Repeat || got != e {
		t.Fatalf("a command inside its deadline was forgotten: %v", seen)
	}
	clock = at.Add(5*time.Minute + time.Millisecond)
	if got, seen := d.Begin("input"); seen != Forgotten || got != nil {
		t.Fatalf("a command past its deadline: %v, want forgotten", seen)
	}
	if _, seen := d.Begin("input"); seen != Forgotten {
		t.Fatal("asking again made it new")
	}
	if len(d.goneQ) > 2*ForgottenPerAnswer || len(d.gone) != len(d.goneQ) {
		t.Fatalf("forgotten ids unbounded: %d", len(d.goneQ))
	}
}

// A stop must never be undone by a concurrent reload of the (older) file.
func TestReloadNeverUndoesConcurrentStop(t *testing.T) {
	for i := 0; i < 300; i++ {
		p := filepath.Join(t.TempDir(), "latch.json")
		l, _ := OpenLatch(p)
		l.Resume()
		done := make(chan struct{})
		go func() { l.Reload(); close(done) }()
		l.SetLocal()
		<-done
		l.Reload()
		if !l.State().Local {
			t.Fatalf("iteration %d: local stop undone by a reload", i)
		}
		l.SetRemote("x")
		l2, _ := OpenLatch(p)
		if !l2.State().Local {
			t.Fatalf("iteration %d: local stop lost on disk", i)
		}
	}
}

func TestDedupPendingSurvivesFloodAndTTL(t *testing.T) {
	d := NewDedup(4096, time.Millisecond)
	original, _ := d.Begin("waiting")
	for i := 0; i < 4200; i++ {
		id := strconv.Itoa(i)
		e, _ := d.Begin(id)
		d.Complete(e, protocol.Ack{ID: id})
	}
	d.now = func() time.Time { return time.Now().Add(time.Hour) }
	if got, seen := d.Begin("waiting"); seen != Repeat || got != original {
		t.Fatal("unfinished entry was evicted")
	}
}
