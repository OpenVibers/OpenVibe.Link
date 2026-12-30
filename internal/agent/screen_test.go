//go:build !windows

package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/mcp"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/video"
)

// startScreenNode runs the real computer plugin with a fake `grim` (a Wayland session) that copies a real JPEG to the
// file it is given, so the screen stream has frames without a display; video may use loopback. more changes the
// plugin's configuration after that.
func startScreenNode(t *testing.T, level string, more ...func(*config.PluginConfig)) *env {
	t.Helper()
	bin := t.TempDir()
	pic := filepath.Join(bin, "screen.jpg")
	img := image.NewRGBA(image.Rect(0, 0, 320, 240))
	for y := 0; y < 240; y++ {
		for x := 0; x < 320; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 160, 255})
		}
	}
	f, err := os.Create(pic)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(f, img, nil); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// grim [-t jpeg -q N] <out>: the output is the last argument.
	script := "#!/bin/sh\nfor last; do :; done\ncp \"" + pic + "\" \"$last\"\n"
	if err := os.WriteFile(filepath.Join(bin, "grim"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	e, _ := startComputerWith(t, level, func(pc *config.PluginConfig, o *Options) {
		pc.Env["PATH"] = bin + string(os.PathListSeparator) + os.Getenv("PATH")
		pc.Env["WAYLAND_DISPLAY"] = "wayland-test"
		pc.Config["notify"] = false
		o.VideoLoopback = true
		for _, f := range more {
			f(pc)
		}
	})
	return e
}

func screenWHIP(t *testing.T) (*video.WHIPReceiver, string) {
	t.Helper()
	w := &video.WHIPReceiver{PublishKey: "ork_screen_test_key"}
	srv := httptest.NewServer(w)
	t.Cleanup(func() { w.Close(); srv.Close() })
	return w, srv.URL + "/whip/ork_screen_test_key"
}

func TestScreenStreamPublishesTheScreenAndStops(t *testing.T) {
	e := startScreenNode(t, "observe")
	whip, url := screenWHIP(t)
	r := e.computerCmd("s1", protocol.KindScreenStream, map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60, "fps": 5}, 20*time.Second)
	d := dataOf(t, r)
	if d["streaming"] != true || d["seconds"] != float64(60) || d["fps"] != float64(5) {
		t.Fatalf("%+v", d)
	}
	deadline := time.Now().Add(20 * time.Second)
	for whip.Packets.Load() < 10 {
		if time.Now().After(deadline) {
			t.Fatalf("no screen video: %+v", e.node.Status().Screen)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st := e.node.Status().Screen; st.State != video.StateLive || st.Until == "" {
		t.Fatalf("status %+v", st)
	}
	if whip.BadAuth.Load() != 0 {
		t.Fatal("the publish key was not sent as the bearer")
	}
	stop := dataOf(t, e.computerCmd("s2", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
	if stop["stopped"] != true {
		t.Fatalf("%+v", stop)
	}
	deadline = time.Now().Add(5 * time.Second)
	for e.node.Status().Screen.State != video.StateOff || whip.Deletes.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("still streaming after stop: %+v (deletes %d)", e.node.Status().Screen, whip.Deletes.Load())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestScreenStreamEndsOnTheKillSwitchAndIsRefusedWhileLatched(t *testing.T) {
	e := startScreenNode(t, "trusted")
	whip, url := screenWHIP(t)
	start := map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key", "fps": 5}
	dataOf(t, e.computerCmd("k1", protocol.KindScreenStream, start, 20*time.Second))
	deadline := time.Now().Add(20 * time.Second)
	for whip.Packets.Load() < 5 {
		if time.Now().After(deadline) {
			t.Fatalf("no screen video: %+v", e.node.Status().Screen)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdStop}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for e.node.Status().Screen.State != video.StateOff {
		if time.Now().After(deadline) {
			t.Fatalf("the kill switch did not end the stream: %+v", e.node.Status().Screen)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if c := nackCode(e.computerCmd("k2", protocol.KindScreenStream, start, 10*time.Second)); c != protocol.FaultLocalStop {
		t.Fatalf("start while latched: %q", c)
	}
}

// screen_stream shows the desk it names, as OpenVibe.Bot's live screen asks (machine-screen.js sends desk for any desk
// but main), never the target's main screen instead (plan items 13 and 22): the core passes the desk to the plugin, so
// a desk that does not run is refused as screen refuses it. machine_use_details offers desk for it, says so and never
// offers take or give.
func TestScreenStreamShowsTheDeskItNamesAsTheDetailsSay(t *testing.T) {
	d, err := mcp.Describe("screen", "screen_stream")
	if err != nil {
		t.Fatal(err)
	}
	props, _ := d.Actions[0].Data["properties"].(map[string]any)
	desk, _ := props["desk"].(map[string]any)
	if desk == nil || desk["pattern"] != screenDesk.String() || desk["default"] != "main" {
		t.Fatalf("the screen_stream details do not offer the desk the target takes: %v", props["desk"])
	}
	if actions, _ := json.Marshal(props["action"]); strings.Contains(string(actions), "take") || strings.Contains(string(actions), "give") {
		t.Fatalf("the screen_stream details offer take or give to a grant: %s", actions)
	}
	policy := strings.Join(d.Actions[0].Policy, " ")
	if !strings.Contains(policy, "start streams the desk named") || !strings.Contains(policy, "not_ready") || strings.Contains(policy, "ignored") {
		t.Fatalf("the screen_stream details do not say it streams the desk named: %v", d.Actions[0].Policy)
	}
	for _, want := range []string{"never the main screen instead", "take and give", "not machine_use actions"} {
		if !strings.Contains(policy, want) {
			t.Fatalf("the screen_stream details do not say %q: %v", want, d.Actions[0].Policy)
		}
	}
	if strings.Contains(policy, "always streams the target's main screen") {
		t.Fatalf("the screen_stream details still say a desk is ignored: %v", d.Actions[0].Policy)
	}

	e := startScreenNode(t, "observe")
	whip, url := screenWHIP(t)
	// The private desk is not running: the plugin refuses a picture of it ...
	if c := nackCode(e.computerCmd("d1", protocol.KindScreen, map[string]any{"desk": "private"}, 10*time.Second)); c != protocol.FaultNotReady {
		t.Fatalf("screen of a private desk that is not running: %q", c)
	}
	// ... and a stream of it the same way, without showing the main screen instead.
	if c := nackCode(e.computerCmd("d2", protocol.KindScreenStream, map[string]any{"action": "start", "desk": "private",
		"whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second)); c != protocol.FaultNotReady {
		t.Fatalf("stream of a private desk that is not running: %q", c)
	}
	if st := e.node.Status().Screen.State; st != video.StateOff || whip.Packets.Load() != 0 {
		t.Fatalf("the person's own screen went live instead of the desk: %q, %d packets", st, whip.Packets.Load())
	}
	// Left out, the desk is main: the target's own screen, at observe too.
	got := dataOf(t, e.computerCmd("d3", protocol.KindScreenStream, map[string]any{"action": "start",
		"whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second))
	if got["streaming"] != true {
		t.Fatalf("%+v", got)
	}
	dataOf(t, e.computerCmd("d4", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
	// desk main is the target's own screen too.
	got = dataOf(t, e.computerCmd("d5", protocol.KindScreenStream, map[string]any{"action": "start", "desk": "main",
		"whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second))
	if got["streaming"] != true {
		t.Fatalf("%+v", got)
	}
	dataOf(t, e.computerCmd("d6", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
}

// An older target drops a screen_stream's desk and streams its owner's own screen (origin/main before plan item 13), so
// the caller's Link sends a start that names a desk only after the target said it streams the desk named. This target
// says so; an older one answers the question with "action is start or stop" and is never sent the start.
func TestScreenStreamNamedDeskStartNeedsTheTargetsYes(t *testing.T) {
	e := startScreenNode(t, "observe")
	answered := e.computerCmd("f1", protocol.KindScreenStream, map[string]any{"action": "features"}, 10*time.Second)
	if d := dataOf(t, answered); !strings.Contains(string(mustJSON(d["features"])), `"desk"`) {
		t.Fatalf("this target does not say it streams the desk named: %+v", d)
	}
	// What the caller's machine_use gets back through the relay from this target (relayAnswerBody, then relayUse).
	body, err := relayAnswerBody("mrl_probe", answered)
	if err != nil {
		t.Fatal(err)
	}
	var reply relayReply
	if err := json.Unmarshal(body, &reply); err != nil || !reply.OK {
		t.Fatalf("relay reply: %s %v", body, err)
	}
	current := responseJSON(map[string]any{"id": "mrl_probe", "machine": "lnk_target", "scope": "screen", "result": publicJSON(reply.Data)})
	older := localctl.Response{Error: "action is start or stop"} // origin/main's screenCommand for any action but start or stop

	private := json.RawMessage(`{"action":"start","desk":"private","whip_url":"https://live.example/whip","publish_key":"k"}`)
	for _, c := range []struct {
		name   string
		data   json.RawMessage
		target localctl.Response
		asked  bool
		ok     bool
	}{
		{"a current target", private, current, true, true},
		{"an older target", private, older, true, false},
		{"a target that answers without saying so", private, responseJSON(map[string]any{"result": map[string]any{"data": map[string]any{}}}), true, false},
		{"a desk in another letter case to an older target", json.RawMessage(`{"action":"start","Desk":"desk-a","whip_url":"https://live.example/whip","publish_key":"k"}`), older, true, false},
		{"a desk that is no string", json.RawMessage(`{"action":"start","desk":7}`), older, true, false},
		{"no desk", json.RawMessage(`{"action":"start","whip_url":"https://live.example/whip","publish_key":"k"}`), older, false, true},
		{"desk main", json.RawMessage(`{"action":"start","desk":"main","whip_url":"https://live.example/whip","publish_key":"k"}`), older, false, true},
		{"a stop", json.RawMessage(`{"action":"stop"}`), older, false, true},
		// A stop that names a desk reaches an older target, which drops the desk and stops; held back for the
		// question, the owner's live screen would keep streaming.
		{"a stop that names a desk to an older target", json.RawMessage(`{"action":"stop","desk":"private"}`), older, false, true},
		{"a stop in another letter case that names a desk", json.RawMessage(`{"Action":"stop","Desk":"desk-a"}`), older, false, true},
		{"a start after a stop key", json.RawMessage(`{"action":"stop","ACTION":"start","desk":"private"}`), older, true, false},
		{"a stop after a start key", json.RawMessage(`{"action":"start","Action":"stop","desk":"private"}`), older, false, true},
		{"an action that is no string", json.RawMessage(`{"action":["stop"],"desk":"private"}`), older, true, false},
		// A desk given twice: a map keeps the null (main), the target's struct keeps "private", an older target streams
		// its owner. It is refused before the target is asked anything, to a current target too.
		{"a desk then a null desk", json.RawMessage(`{"action":"start","desk":"private","desk":null,"whip_url":"https://live.example/whip","publish_key":"k"}`), older, false, false},
		{"a desk then a null desk to a current target", json.RawMessage(`{"action":"start","desk":"private","desk":null,"whip_url":"https://live.example/whip","publish_key":"k"}`), current, false, false},
		{"a desk then a null in a folded letter case", json.RawMessage(`{"action":"start","desk":"private","de\u017fk":null}`), older, false, false},
		{"a stop that gives desk twice", json.RawMessage(`{"action":"stop","desk":"private","desk":null}`), older, false, true},
	} {
		var asked []string
		err := screenDeskSupported(c.data, func(data json.RawMessage) localctl.Response {
			asked = append(asked, string(data))
			return c.target
		})
		if (err == nil) != c.ok {
			t.Fatalf("%s: %v, want ok %v", c.name, err, c.ok)
		}
		if c.asked != (len(asked) == 1) || len(asked) > 1 || (c.asked && asked[0] != string(screenStreamProbe)) {
			t.Fatalf("%s: asked %q; only the question may reach the target, never the start", c.name, asked)
		}
		if err != nil && !strings.Contains(err.Error(), "nothing was started") {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	if st := e.node.Status().Screen.State; st != video.StateOff {
		t.Fatalf("the question put the screen live: %q", st)
	}
}

// olderScreenPlugin is the computer plugin's screen_stream as it was before plan item 13 (cca8109, installed on its
// own beside a current Link): it drops the desk, captures the person's own screen and says nothing of a desk.
const olderScreenPlugin = `import sys
import openvibe_computer as oc
from openvibe_computer.link_egress import LinkComputer
from openvibe_plugin import run
current = oc.Computer._screen_stream
def older(self, v, env=None, desk=None, page=False):
    out = current(self, v)
    if isinstance(out, dict):
        out.pop("desk", None)
    return out
oc.Computer._screen_stream = older
oc.Computer._desk_env = lambda self, v: None
sys.exit(run(LinkComputer()))
`

// The target says it streams the desk named whatever plugin it runs, so the core publishes a desk's live screen only
// once the plugin's answer names that desk (plan item 13). An older plugin answers a private desk's start with the
// person's own screen: it is refused before anything reaches OpenVibe.Live, and the plugin is told to stop.
func TestScreenStreamPublishesADeskOnlyWhenThePluginNamesIt(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	e := startScreenNode(t, "observe", func(pc *config.PluginConfig) {
		pc.Command = []string{py, "-c", olderScreenPlugin}
	})
	whip, url := screenWHIP(t)
	for _, desk := range []string{"private", "desk-a"} {
		r := e.computerCmd("older-"+desk, protocol.KindScreenStream, map[string]any{"action": "start", "desk": desk, "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 30}, 20*time.Second)
		if n := nackOf(t, r); n.FaultCode != protocol.FaultUnsupported || !strings.Contains(n.Message, "nothing was published") || !strings.Contains(n.Message, desk) {
			t.Fatalf("an older plugin's answer to a %s start: %+v", desk, n)
		}
		if st := e.node.Status().Screen.State; st != video.StateOff || whip.Packets.Load() != 0 {
			t.Fatalf("the person's own screen went live for desk %s: %q, %d packets", desk, st, whip.Packets.Load())
		}
	}
	// The same plugin still streams the person's own screen when that is what was asked for.
	if d := dataOf(t, e.computerCmd("older-main", protocol.KindScreenStream, map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 30}, 20*time.Second)); d["streaming"] != true {
		t.Fatalf("main: %+v", d)
	}
	dataOf(t, e.computerCmd("older-stop", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
}

// racingScreenPlugin answers the first private desk start only when the test writes a line to $RACE_RELEASE (a FIFO),
// so its answer is read after a later start or stop was handed on, as when each answer's goroutine runs in the other
// order. Every other start is answered at once. To $RACE_STOPS (a FIFO) it writes {"held": id} once it holds that
// start, and each stop's value that carries a sid or a by. No capture runs: what matters is which start the core
// publishes. With $RACE_LEGACY it answers as the computer plugin before plan item 13 does (no sid_scoped: a stop's sid
// means nothing to it) and writes every stop; with $RACE_HELD it refuses, and writes, every start and stop marked as
// another machine's grant's, as the computer plugin does while the person holds a desk from the live screen.
// $RACE_HOLD names the desks (main, private) whose first start it holds in place of the private desk's; with
// $RACE_REFUSE_PRIVATE it refuses a private desk start as not_ready, as for a desk that is stopped (held too when
// private is in $RACE_HOLD). A released line "go" answers the oldest start held, any other line the one of that id.
const racingScreenPlugin = `import json, os, sys, threading
from openvibe_computer.link_egress import LinkComputer
from openvibe_plugin import run, Deferred, Fault
def tell(v):
    fd = os.open(os.environ["RACE_STOPS"], os.O_WRONLY | os.O_NONBLOCK)
    os.write(fd, (json.dumps(v, sort_keys=True) + "\n").encode())
    os.close(fd)
HOLD = os.environ.get("RACE_HOLD", "private").split(",")
class Racing(LinkComputer):
    held = ()
    waiting = None
    def hold(self, cid, done):
        if self.waiting is None:
            self.waiting, self.order, self.lock = {}, [], threading.Lock()
            threading.Thread(target=self.release, daemon=True).start()
        with self.lock:
            self.waiting[cid] = done
            self.order.append(cid)
        tell({"held": cid})
        raise Deferred()
    def release(self):
        with open(os.environ["RACE_RELEASE"]) as f:
            while True:
                name = f.readline().strip()
                with self.lock:
                    cid = self.order[0] if name == "go" else name
                    self.order.remove(cid)
                    done = self.waiting.pop(cid)
                done()
    def handle(self, cmd):
        v = cmd.value or {}
        if cmd.kind == "screen_stream" and v.get("by") == "machine" and os.environ.get("RACE_HELD"):
            tell(v)
            raise Fault("not_allowed", "the person took over a desk from this live screen")
        if cmd.kind == "screen_stream" and v.get("action") == "start":
            desk = v.get("desk") or "main"
            hold = desk in HOLD and desk not in self.held
            if hold:
                self.held = self.held + (desk,)
            if desk == "private" and os.environ.get("RACE_REFUSE_PRIVATE"):
                if hold:
                    self.hold(cmd.id, lambda: self.fail(cmd.id, "not_ready", "start the private desk first (desk start)"))
                raise Fault("not_ready", "start the private desk first (desk start)")
            out = {"streaming": True, "sid": desk + "-" + cmd.id, "seconds": v.get("seconds"), "fps": v.get("fps"),
                   "tool": "grim", "desk": desk}
            if not os.environ.get("RACE_LEGACY"):
                out["sid_scoped"] = True
            if not hold:
                return out
            self.hold(cmd.id, lambda: self.complete(cmd.id, out))
        if cmd.kind == "screen_stream" and v.get("action") == "stop":
            if v.get("sid") or v.get("by") or os.environ.get("RACE_LEGACY"):
                tell(v)
            return {"streaming": False, "stopped": False}
        return super().handle(cmd)
sys.exit(run(Racing()))
`

// racingScreenNode runs racingScreenPlugin → the node, the release FIFO's write end and the stops FIFO's lines. more
// are its environment's KEY=value switches (RACE_LEGACY, RACE_HELD).
func racingScreenNode(t *testing.T, more ...string) (*env, *os.File, *bufio.Reader, *os.File) {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	dir := t.TempDir()
	release, stops := filepath.Join(dir, "release"), filepath.Join(dir, "stops")
	for _, f := range []string{release, stops} {
		if err := syscall.Mkfifo(f, 0o600); err != nil {
			t.Skip("no FIFOs here: ", err)
		}
	}
	// Read-write ends never block on open and keep the FIFO open on this side for the whole test.
	rel, err := os.OpenFile(release, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.OpenFile(stops, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rel.Close(); st.Close() })
	e := startScreenNode(t, "observe", func(pc *config.PluginConfig) {
		pc.Command = []string{py, "-c", racingScreenPlugin}
		pc.Env["RACE_RELEASE"], pc.Env["RACE_STOPS"] = release, stops
		for _, kv := range more {
			k, v, _ := strings.Cut(kv, "=")
			pc.Env[k] = v
		}
	})
	return e, rel, bufio.NewReader(st), st
}

// nextTold is the next line the racing plugin wrote (a start it holds, a stop with a sid), or a failure after 20 s.
func nextTold(t *testing.T, r *bufio.Reader, f *os.File) string {
	t.Helper()
	_ = f.SetReadDeadline(time.Now().Add(20 * time.Second))
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("the racing plugin did not say what it was told: %v", err)
	}
	return strings.TrimSpace(line)
}

// Two starts overlap (a private desk, then the person's own screen): the private desk's answer is read last. It was
// published then, on the private desk's endpoint, while the plugin captured the person's own screen. A start that a
// newer start or stop reached the plugin before is refused, nothing of it is published, and the plugin is told to end
// that capture by its id, never the newer one (plan item 13, review of 59742dee).
func TestScreenStreamPublishesOnlyTheNewestStartWhenStartsOverlap(t *testing.T) {
	e, release, stops, stopsFile := racingScreenNode(t)
	privWHIP, privURL := screenWHIP(t)
	_, mainURL := screenWHIP(t)
	private, _ := json.Marshal(map[string]any{"action": "start", "desk": "private", "whip_url": privURL, "publish_key": "ork_screen_test_key", "seconds": 60})
	if err := e.conn.Command(protocol.Command{ID: "p1", Kind: protocol.KindScreenStream, Value: private}, 20000); err != nil {
		t.Fatal(err)
	}
	if got := nextTold(t, stops, stopsFile); got != `{"held": "p1"}` {
		t.Fatalf("the plugin did not hold the start: %s", got)
	}
	if d := dataOf(t, e.computerCmd("m1", protocol.KindScreenStream, map[string]any{"action": "start", "whip_url": mainURL, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second)); d["streaming"] != true {
		t.Fatalf("main: %+v", d)
	}
	if _, err := release.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
	r, err := e.conn.Reply("p1", 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n := nackOf(t, r); n.FaultCode != protocol.FaultExpired || !strings.Contains(n.Message, "nothing was published") {
		t.Fatalf("a private desk start answered after the main one: %+v", n)
	}
	if got := nextTold(t, stops, stopsFile); got != `{"action": "stop", "sid": "private-p1"}` {
		t.Fatalf("the superseded capture's stop: %s", got)
	}
	e.node.screen.mu.Lock()
	cur := e.node.screen.cur
	e.node.screen.mu.Unlock()
	if cur == nil || cur.sid != "main-m1" || cur.desk != "" {
		t.Fatalf("the running stream is not the newest start: %+v", cur)
	}
	if privWHIP.Packets.Load() != 0 {
		t.Fatalf("the private desk's endpoint got %d packets", privWHIP.Packets.Load())
	}
	dataOf(t, e.computerCmd("m1-stop", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
}

// A stop handed on before a start's answer is read: the late answer used to revive the stream after the stop.
func TestScreenStreamStartAnsweredAfterAStopIsNotPublished(t *testing.T) {
	e, release, stops, stopsFile := racingScreenNode(t)
	whip, url := screenWHIP(t)
	private, _ := json.Marshal(map[string]any{"action": "start", "desk": "private", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60})
	if err := e.conn.Command(protocol.Command{ID: "p2", Kind: protocol.KindScreenStream, Value: private}, 20000); err != nil {
		t.Fatal(err)
	}
	if got := nextTold(t, stops, stopsFile); got != `{"held": "p2"}` {
		t.Fatalf("the plugin did not hold the start: %s", got)
	}
	dataOf(t, e.computerCmd("s2", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
	if _, err := release.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
	r, err := e.conn.Reply("p2", 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n := nackOf(t, r); n.FaultCode != protocol.FaultExpired {
		t.Fatalf("a start answered after a stop: %+v", n)
	}
	if got := nextTold(t, stops, stopsFile); got != `{"action": "stop", "sid": "private-p2"}` {
		t.Fatalf("the late capture's stop: %s", got)
	}
	if st := e.node.Status().Screen.State; st != video.StateOff || whip.Packets.Load() != 0 {
		t.Fatalf("a stopped stream went live: %q, %d packets", st, whip.Packets.Load())
	}
}

// Another machine's grant stops the live screen (plan item 22: the plugin is asked first, "by": "machine") while a
// start's answer is awaited: that start is superseded as by the person's own stop, also when the plugin's answer to the
// stop comes later, and nothing of it is published. Only the core marks a stop as a grant's: a caller's own "by" is an
// unknown field.
func TestScreenStreamStartAnsweredAfterAGrantsStopIsNotPublished(t *testing.T) {
	e, release, stops, stopsFile := racingScreenNode(t)
	whip, url := screenWHIP(t)
	if c := nackCode(e.computerCmd("by", protocol.KindScreenStream, map[string]any{"action": "stop", "by": "machine"}, 10*time.Second)); c != protocol.FaultBadValue {
		t.Fatalf("a caller's own by: %q", c)
	}
	private, _ := json.Marshal(map[string]any{"action": "start", "desk": "private", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60})
	if err := e.conn.Command(protocol.Command{ID: "p4", Kind: protocol.KindScreenStream, Value: private}, 20000); err != nil {
		t.Fatal(err)
	}
	if got := nextTold(t, stops, stopsFile); got != `{"held": "p4"}` {
		t.Fatalf("the plugin did not hold the start: %s", got)
	}
	stop, _ := json.Marshal(map[string]any{"action": "stop"})
	if err := e.conn.Command(protocol.Command{ID: "g4", Kind: protocol.KindScreenStream, Value: stop, Operator: &protocol.Operator{Subject: "lnk_peer", Role: "machine"}}, 20000); err != nil {
		t.Fatal(err)
	}
	if r, err := e.conn.Reply("g4", 10*time.Second); err != nil {
		t.Fatal(err)
	} else if d := dataOf(t, r); d["streaming"] != false {
		t.Fatalf("the grant's stop: %+v", d)
	}
	if got := nextTold(t, stops, stopsFile); got != `{"action": "stop", "by": "machine"}` {
		t.Fatalf("the grant's stop reached the plugin as: %s", got)
	}
	if _, err := release.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
	r, err := e.conn.Reply("p4", 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n := nackOf(t, r); n.FaultCode != protocol.FaultExpired {
		t.Fatalf("a start answered after a grant's stop: %+v", n)
	}
	// With the grant's authority that superseded it: never a way past the plugin's check of a held desk.
	if got := nextTold(t, stops, stopsFile); got != `{"action": "stop", "by": "machine", "sid": "private-p4"}` {
		t.Fatalf("the late capture's stop: %s", got)
	}
	if st := e.node.Status().Screen.State; st != video.StateOff || whip.Packets.Load() != 0 {
		t.Fatalf("a stream stopped by a grant went live: %q, %d packets", st, whip.Packets.Load())
	}
}

// The kill switch latched while the plugin's answer to a start was awaited: the late answer used to install the
// publisher anyway (the stream then ended at the next quarter-second check, after it had begun to publish).
func TestScreenStreamStartAnsweredAfterTheKillSwitchIsNotPublished(t *testing.T) {
	e, release, stops, stopsFile := racingScreenNode(t)
	whip, url := screenWHIP(t)
	private, _ := json.Marshal(map[string]any{"action": "start", "desk": "private", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60})
	if err := e.conn.Command(protocol.Command{ID: "p3", Kind: protocol.KindScreenStream, Value: private}, 20000); err != nil {
		t.Fatal(err)
	}
	if got := nextTold(t, stops, stopsFile); got != `{"held": "p3"}` {
		t.Fatalf("the plugin did not hold the start: %s", got)
	}
	if _, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdStop}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := release.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
	r, err := e.conn.Reply("p3", 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n := nackOf(t, r); n.FaultCode != protocol.FaultLocalStop || !strings.Contains(n.Message, "nothing was published") {
		t.Fatalf("a start answered after the kill switch: %+v", n)
	}
	if got := nextTold(t, stops, stopsFile); got != `{"action": "stop", "sid": "private-p3"}` {
		t.Fatalf("the late capture's stop: %s", got)
	}
	if st := e.node.Status().Screen.State; st != video.StateOff || whip.Packets.Load() != 0 {
		t.Fatalf("a stream went live after the kill switch: %q, %d packets", st, whip.Packets.Load())
	}
}

// mainScreenPlugin is the computer plugin as it is on main before plan item 13, beside a core updated on its own: it
// acknowledges a desk start with that desk and a sid, but says no sid_scoped, tags none of its frames and reads no sid
// on a stop (it ends whatever runs). No private desk runs here, so it captures the fake grim's picture for the desk.
const mainScreenPlugin = `import sys
import openvibe_computer as oc
from openvibe_computer.link_egress import LinkComputer
from openvibe_plugin import run
current = oc.Computer._screen_stream
def as_on_main(self, v, env=None, desk=None, page=False):
    if v.get("action") == "stop":
        v = {k: x for k, x in v.items() if k != "sid"}
    out = current(self, v)
    if isinstance(out, dict) and out.get("streaming"):
        out.pop("sid_scoped", None)
        out["desk"] = v.get("desk") or "main"
    return out
oc.Computer._screen_stream = as_on_main
oc.Computer._desk_env = lambda self, v: None
emit = oc.Computer.emit_video
def untagged(self, path, format="jpeg", **fields):
    fields.pop("sid", None)
    return emit(self, path, format=format, **fields)
oc.Computer.emit_video = untagged
sys.exit(run(LinkComputer()))
`

// Only the core updated (review of 38255fa5): the computer plugin from main acknowledged a private desk's start with
// the desk and a sid, so the core published it, then dropped every frame for carrying no sid: a live, black stream.
// A plugin that does not say sid_scoped has its untagged frames taken for the stream its start published.
func TestScreenStreamShowsADeskFromAPluginThatTagsNoFrames(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	e := startScreenNode(t, "observe", func(pc *config.PluginConfig) {
		pc.Command = []string{py, "-c", mainScreenPlugin}
	})
	whip, url := screenWHIP(t)
	d := dataOf(t, e.computerCmd("pm1", protocol.KindScreenStream, map[string]any{"action": "start", "desk": "private", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60, "fps": 5}, 20*time.Second))
	if d["streaming"] != true {
		t.Fatalf("a private desk start: %+v", d)
	}
	e.node.screen.mu.Lock()
	cur := e.node.screen.cur
	e.node.screen.mu.Unlock()
	if cur == nil || cur.desk != "private" || cur.scoped {
		t.Fatalf("the running stream: %+v", cur)
	}
	tick, deadline := time.NewTicker(25*time.Millisecond), time.NewTimer(20*time.Second)
	defer tick.Stop()
	defer deadline.Stop()
	for whip.Packets.Load() < 5 {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("the private desk's stream is live with no picture: %d packets, %+v", whip.Packets.Load(), e.node.Status().Screen)
		}
	}
	dataOf(t, e.computerCmd("pm1-stop", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
}

// Starts overlap on a plugin that does not say sid_scoped (review of 38255fa5): the core told it to stop the
// superseded capture by its sid, which that plugin ignores, so it ended the newer capture, the one being published.
// An older plugin is told nothing for a capture a newer start was handed on after: that start replaced it.
func TestScreenStreamNeverStopsTheNewerCaptureOfAPluginThatIgnoresTheSid(t *testing.T) {
	e, release, stops, stopsFile := racingScreenNode(t, "RACE_LEGACY=1")
	_, privURL := screenWHIP(t)
	_, mainURL := screenWHIP(t)
	private, _ := json.Marshal(map[string]any{"action": "start", "desk": "private", "whip_url": privURL, "publish_key": "ork_screen_test_key", "seconds": 60})
	if err := e.conn.Command(protocol.Command{ID: "l1", Kind: protocol.KindScreenStream, Value: private}, 20000); err != nil {
		t.Fatal(err)
	}
	if got := nextTold(t, stops, stopsFile); got != `{"held": "l1"}` {
		t.Fatalf("the plugin did not hold the start: %s", got)
	}
	if d := dataOf(t, e.computerCmd("lm1", protocol.KindScreenStream, map[string]any{"action": "start", "whip_url": mainURL, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second)); d["streaming"] != true {
		t.Fatalf("main: %+v", d)
	}
	if _, err := release.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
	r, err := e.conn.Reply("l1", 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n := nackOf(t, r); n.FaultCode != protocol.FaultExpired {
		t.Fatalf("a private desk start answered after the main one: %+v", n)
	}
	// Any stop for l1 was handed on before its answer was sent: the next stop the plugin sees must be this one.
	dataOf(t, e.computerCmd("lm1-stop", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
	if got := nextTold(t, stops, stopsFile); got != `{"action": "stop"}` {
		t.Fatalf("the plugin was told to stop the newer capture first: %s", got)
	}
}

// A main-screen start is awaited when the person asks for a private desk that is stopped; the plugin refuses that one
// and still captures the main screen (review of 66c04515). The private desk's start advanced the newest start, so the
// main one's late answer (expired: the private one superseded it) skipped its stop, and a plugin that ignores a stop's
// sid wrote screenshots nobody published for up to 30 minutes. Its stop is sent once every newer start was answered and
// refused, in either order of the two answers; when the plugin said yes to the newer one, none is (it replaced it).
func TestScreenStreamStopsASupersededCaptureWhenTheNewerStartIsRefused(t *testing.T) {
	for _, c := range []struct {
		name    string
		env     []string
		refused bool
		order   []string // the starts the plugin answers, in this order
	}{
		{"refused, its answer read first", []string{"RACE_HOLD=main", "RACE_REFUSE_PRIVATE=1"}, true, []string{"m1"}},
		{"refused, its answer read last", []string{"RACE_HOLD=main,private", "RACE_REFUSE_PRIVATE=1"}, true, []string{"m1", "p1"}},
		{"accepted, its answer read last", []string{"RACE_HOLD=main,private"}, false, []string{"m1", "p1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, release, stops, stopsFile := racingScreenNode(t, append([]string{"RACE_LEGACY=1"}, c.env...)...)
			_, mainURL := screenWHIP(t)
			privWHIP, privURL := screenWHIP(t)
			main, _ := json.Marshal(map[string]any{"action": "start", "whip_url": mainURL, "publish_key": "ork_screen_test_key", "seconds": 60})
			if err := e.conn.Command(protocol.Command{ID: "m1", Kind: protocol.KindScreenStream, Value: main}, 20000); err != nil {
				t.Fatal(err)
			}
			if got := nextTold(t, stops, stopsFile); got != `{"held": "m1"}` {
				t.Fatalf("the plugin did not hold the main start: %s", got)
			}
			private, _ := json.Marshal(map[string]any{"action": "start", "desk": "private", "whip_url": privURL, "publish_key": "ork_screen_test_key", "seconds": 60})
			if err := e.conn.Command(protocol.Command{ID: "p1", Kind: protocol.KindScreenStream, Value: private}, 20000); err != nil {
				t.Fatal(err)
			}
			if len(c.order) == 1 {
				if r, err := e.conn.Reply("p1", 20*time.Second); err != nil || nackCode(r) != protocol.FaultNotReady {
					t.Fatalf("the stopped private desk's start: %#v %v", r, err)
				}
			} else if got := nextTold(t, stops, stopsFile); got != `{"held": "p1"}` {
				t.Fatalf("the plugin did not hold the private start: %s", got)
			}
			for _, id := range c.order {
				if _, err := release.WriteString(id + "\n"); err != nil {
					t.Fatal(err)
				}
				r, err := e.conn.Reply(id, 20*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case id == "m1":
					if n := nackOf(t, r); n.FaultCode != protocol.FaultExpired {
						t.Fatalf("the main start answered after the private one: %+v", n)
					}
				case c.refused:
					if nackCode(r) != protocol.FaultNotReady {
						t.Fatalf("the stopped private desk's start: %#v", r)
					}
				default:
					if d := dataOf(t, r); d["streaming"] != true {
						t.Fatalf("the private desk's start: %+v", d)
					}
				}
			}
			// A grant's stop marks where the core's own stops end: what the plugin is told before it is what the core
			// sent for the superseded capture.
			g, _ := json.Marshal(map[string]any{"action": "stop"})
			if err := e.conn.Command(protocol.Command{ID: "g1", Kind: protocol.KindScreenStream, Value: g, Operator: &protocol.Operator{Subject: "lnk_peer", Role: "machine"}}, 20000); err != nil {
				t.Fatal(err)
			}
			want := `{"action": "stop", "by": "machine"}`
			if c.refused {
				if got := nextTold(t, stops, stopsFile); got != `{"action": "stop"}` {
					t.Fatalf("the main capture the plugin still runs was not told to stop: %s", got)
				}
			}
			if got := nextTold(t, stops, stopsFile); got != want {
				t.Fatalf("the plugin was told, before the grant's stop: %s", got)
			}
			if _, err := e.conn.Reply("g1", 10*time.Second); err != nil {
				t.Fatal(err)
			}
			if c.refused && (e.node.Status().Screen.State != video.StateOff || privWHIP.Packets.Load() != 0) {
				t.Fatalf("something was published: %+v, %d packets", e.node.Status().Screen, privWHIP.Packets.Load())
			}
		})
	}
}

// The plugin crashes while it shows a private desk through frames that name no capture, and starts again. Its capture
// died with it, but its stream stayed published: the restarted plugin's first capture (the person's own screen) fed the
// private desk's viewer until that start's answer was read (review of 66c04515). A stream fed by a plugin's frames
// ends when that plugin's process does.
func TestScreenStreamFedByFramesEndsWhenItsPluginGoesDown(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	e := startScreenNode(t, "observe", func(pc *config.PluginConfig) {
		pc.Command = []string{py, "-c", mainScreenPlugin}
	})
	_, url := screenWHIP(t)
	if d := dataOf(t, e.computerCmd("pc1", protocol.KindScreenStream, map[string]any{"action": "start", "desk": "private", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second)); d["streaming"] != true {
		t.Fatalf("a private desk start: %+v", d)
	}
	e.node.screen.mu.Lock()
	was := e.node.screen.cur
	e.node.screen.mu.Unlock()
	if was == nil || was.desk != "private" || was.scoped {
		t.Fatalf("the running stream: %+v", was)
	}
	pid := e.node.mgr.Get("computer").Info().PID
	if pid <= 0 {
		t.Fatal("no plugin process")
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-was.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the private desk's stream outlived the plugin process that captured it")
	}
	e.node.screen.mu.Lock()
	cur := e.node.screen.cur
	e.node.screen.mu.Unlock()
	if cur != nil {
		t.Fatalf("a stream still runs after its plugin went down: %+v", cur)
	}
}

// The person's start is awaited when another machine's grant stops the live screen and the plugin refuses that stop
// (the person took the desk over from the capture the start began). The stop used to supersede the start before the
// plugin said yes: the start was not published, and its capture was ended without "by": "machine", past the plugin's
// check of the held desk, so the desk was the grant's agent's again (review of 38255fa5). A grant's stop or start
// takes effect only once the plugin agreed.
func TestScreenStreamGrantsRefusedStopOrStartSupersedesNothing(t *testing.T) {
	for _, name := range []string{"stop", "start"} {
		t.Run(name, func(t *testing.T) {
			e, release, stops, stopsFile := racingScreenNode(t, "RACE_HELD=1")
			_, url := screenWHIP(t)
			private, _ := json.Marshal(map[string]any{"action": "start", "desk": "private", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60})
			if err := e.conn.Command(protocol.Command{ID: "h1", Kind: protocol.KindScreenStream, Value: private}, 20000); err != nil {
				t.Fatal(err)
			}
			if got := nextTold(t, stops, stopsFile); got != `{"held": "h1"}` {
				t.Fatalf("the plugin did not hold the start: %s", got)
			}
			grant := map[string]any{"action": "stop"}
			if name == "start" {
				_, grantURL := screenWHIP(t)
				grant = map[string]any{"action": "start", "whip_url": grantURL, "publish_key": "ork_screen_test_key", "seconds": 60}
			}
			b, _ := json.Marshal(grant)
			if err := e.conn.Command(protocol.Command{ID: "hg", Kind: protocol.KindScreenStream, Value: b, Operator: &protocol.Operator{Subject: "lnk_peer", Role: "machine"}}, 20000); err != nil {
				t.Fatal(err)
			}
			if r, err := e.conn.Reply("hg", 10*time.Second); err != nil || nackCode(r) != protocol.FaultNotAllowed {
				t.Fatalf("the grant's %s, which the plugin refused: %#v %v", name, r, err)
			}
			if got := nextTold(t, stops, stopsFile); !strings.Contains(got, `"by": "machine"`) || !strings.Contains(got, `"action": "`+name+`"`) {
				t.Fatalf("the grant's %s reached the plugin as: %s", name, got)
			}
			if _, err := release.WriteString("go\n"); err != nil {
				t.Fatal(err)
			}
			r, err := e.conn.Reply("h1", 20*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if d := dataOf(t, r); d["streaming"] != true {
				t.Fatalf("the person's start, after a grant's refused %s: %+v", name, d)
			}
			e.node.screen.mu.Lock()
			cur := e.node.screen.cur
			e.node.screen.mu.Unlock()
			if cur == nil || cur.sid != "private-h1" {
				t.Fatalf("the running stream is not the person's: %+v", cur)
			}
			// Any stop for h1's capture was handed on before its answer was sent: the next stop the plugin sees must be
			// this grant's (refused again), never one that ended the capture the person holds a desk from.
			g2, _ := json.Marshal(map[string]any{"action": "stop"})
			if err := e.conn.Command(protocol.Command{ID: "hg2", Kind: protocol.KindScreenStream, Value: g2, Operator: &protocol.Operator{Subject: "lnk_peer", Role: "machine"}}, 20000); err != nil {
				t.Fatal(err)
			}
			if got := nextTold(t, stops, stopsFile); got != `{"action": "stop", "by": "machine"}` {
				t.Fatalf("the plugin was told to end the person's capture: %s", got)
			}
			if r, err := e.conn.Reply("hg2", 10*time.Second); err != nil || nackCode(r) != protocol.FaultNotAllowed {
				t.Fatalf("the grant's second stop: %#v %v", r, err)
			}
			e.node.screen.mu.Lock()
			still := e.node.screen.cur
			e.node.screen.mu.Unlock()
			if still != cur {
				t.Fatal("a grant's refused stop ended the person's live screen")
			}
			dataOf(t, e.computerCmd("h1-stop", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
		})
	}
}

type pushedFrames struct{ paths []string }

func (p *pushedFrames) Name() string                                        { return "test" }
func (p *pushedFrames) Run(ctx context.Context, _ func(video.Sample)) error { <-ctx.Done(); return nil }
func (p *pushedFrames) RequestKeyframe()                                    {}
func (p *pushedFrames) Push(path string)                                    { p.paths = append(p.paths, path) }

// A frame reaches the running stream only when it names the capture the start's answer named. The computer plugin's
// frames carried no id, so a frame of the person's own screen fed a private desk's stream. A frame without one feeds
// only a stream whose plugin did not say sid_scoped (the computer plugin before plan item 13, which tags no frame: a
// private desk's frames from it were all dropped, the stream live and black, after the core alone was updated).
func TestScreenFramesFeedOnlyTheCaptureTheirStartNamed(t *testing.T) {
	cases := []struct {
		desk   string
		scoped bool
		frame  map[string]any
		want   bool
	}{
		{"private", true, map[string]any{"path": "f", "sid": "A"}, true},
		{"private", true, map[string]any{"path": "f", "sid": "B"}, false},
		{"private", true, map[string]any{"path": "f"}, false},
		{"private", true, map[string]any{"path": "f", "sid": 7}, false},
		{"desk-a", true, map[string]any{"path": "f"}, false},
		{"", true, map[string]any{"path": "f", "sid": "A"}, true},
		{"", true, map[string]any{"path": "f", "sid": "B"}, false},
		{"", true, map[string]any{"path": "f", "sid": ""}, false},
		{"", true, map[string]any{"path": "f"}, false},
		{"private", false, map[string]any{"path": "f"}, true},
		{"desk-a", false, map[string]any{"path": "f"}, true},
		{"", false, map[string]any{"path": "f"}, true},
		{"private", false, map[string]any{"path": "f", "sid": "B"}, false},
	}
	for _, c := range cases {
		src := &pushedFrames{}
		n := &Agent{}
		n.screen.cur = &screenStream{src: src, from: "computer", sid: "A", desk: c.desk, scoped: c.scoped}
		n.screenFrame(plugins.Output{Plugin: "computer", Kind: plugins.OutVideo, Data: c.frame})
		n.screenFrame(plugins.Output{Plugin: "other", Kind: plugins.OutVideo, Data: map[string]any{"path": "g", "sid": "A"}})
		if got := len(src.paths) == 1; got != c.want || (got && src.paths[0] != "f") {
			t.Errorf("desk %q, scoped %v, frame %v: pushed %v, want %v", c.desk, c.scoped, c.frame, src.paths, c.want)
		}
	}
}

// A screen_stream or desk.stream start that arrives after its deadline is refused as expired before the plugin or
// OpenVibe.Live sees it (plan item 13): it used to be handed on before the deadline was looked at, so a start Bot had
// given up on still put the screen live. What only ends or hides a stream still runs late: a stop, a curtain raised.
func TestScreenAndDeskStreamStartsRefusedAfterTheirDeadline(t *testing.T) {
	e := startScreenNode(t, "trusted")
	whip, url := screenWHIP(t)
	late := func(id, kind string, value map[string]any) protocol.Message {
		t.Helper()
		b, _ := json.Marshal(value)
		// Sent with a one-second deadline, five seconds ago.
		if err := e.conn.CommandLate(protocol.Command{ID: id, Kind: kind, Value: b}, 1000, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		r, err := e.conn.Reply(id, 20*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, c := range []struct {
		id, kind string
		value    map[string]any
	}{
		{"late-screen", protocol.KindScreenStream, map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60}},
		{"late-desk", protocol.KindScreenStream, map[string]any{"action": "start", "desk": "private", "whip_url": url, "publish_key": "ork_screen_test_key"}},
		{"late-live", protocol.KindDeskStream, map[string]any{"action": "start", "desk": "private"}},
		{"late-lower", protocol.KindDeskStream, map[string]any{"action": "curtain", "up": false}},
	} {
		if code := nackCode(late(c.id, c.kind, c.value)); code != protocol.FaultExpired {
			t.Fatalf("%s %v after its deadline: %q, want expired", c.kind, c.value, code)
		}
	}
	if st := e.node.Status().Screen.State; st != video.StateOff || whip.Packets.Load() != 0 {
		t.Fatalf("a start after its deadline put the screen live: %q, %d packets", st, whip.Packets.Load())
	}
	// Ending or hiding still runs late.
	if d := dataOf(t, late("late-stop", protocol.KindScreenStream, map[string]any{"action": "stop"})); d["streaming"] != false {
		t.Fatalf("a late screen_stream stop: %+v", d)
	}
	if d := dataOf(t, late("late-desk-stop", protocol.KindDeskStream, map[string]any{"action": "stop"})); d["stopping"] != false {
		t.Fatalf("a late desk.stream stop: %+v", d)
	}
	if code := nackCode(late("late-raise", protocol.KindDeskStream, map[string]any{"action": "curtain", "up": true})); code != protocol.FaultNotReady {
		t.Fatalf("a late curtain raise reaches the stream (none runs here): %q", code)
	}
	// In time, the same start streams.
	if d := dataOf(t, e.computerCmd("timely", protocol.KindScreenStream, map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second)); d["streaming"] != true {
		t.Fatalf("%+v", d)
	}
	dataOf(t, e.computerCmd("timely-stop", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
}

func TestScreenStreamRefusesBadTargets(t *testing.T) {
	e := startScreenNode(t, "observe")
	for i, v := range []map[string]any{
		{"action": "start", "whip_url": "http://203.0.113.5/whip/k", "publish_key": "k"},
		{"action": "start", "whip_url": "https://user:pw@openre.stream/whip/k", "publish_key": "k"},
		{"action": "start", "whip_url": "https://openre.stream/whip/k"},
		{"action": "watch"},
	} {
		r := e.computerCmd("b"+string(rune('0'+i)), protocol.KindScreenStream, v, 10*time.Second)
		if c := nackCode(r); c != protocol.FaultBadValue {
			t.Fatalf("%v: %q", v, c)
		}
	}
	if st := e.node.Status().Screen.State; st != video.StateOff {
		t.Fatalf("%q", st)
	}
}

// Plan item 13: the core rebuilds screen_stream and desk.stream before the plugin sees them, so it refuses a field
// those kinds do not read, naming it, before anything streams or Live is asked: a "secconds" streamed for the default
// ten minutes and an "allow_site" streamed with the machine's own allow list. A desk's live screen is that desk's: the
// desk reaches the plugin (a desk that does not run is refused), never the person's own screen instead.
func TestScreenAndDeskStreamRefuseUnknownFieldsAndShowTheDeskTheyName(t *testing.T) {
	e := startScreenNode(t, "trusted")
	whip, url := screenWHIP(t)
	start := func(extra map[string]any) map[string]any {
		v := map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key"}
		for k, x := range extra {
			v[k] = x
		}
		return v
	}
	for i, c := range []struct {
		kind  string
		value map[string]any
		want  string
	}{
		{protocol.KindScreenStream, start(map[string]any{"secconds": 60}), "screen_stream does not take secconds: it takes action, app, desk, fps, publish_key, seconds, whip_url"},
		{protocol.KindScreenStream, start(map[string]any{"Seconds": 60}), "screen_stream does not take Seconds:"},
		{protocol.KindScreenStream, start(map[string]any{"a": 1, "b": 2, "c": 3, "\x1b[2Jd\u202e": 4}), "screen_stream does not take \\x1b[2Jd\\u202e, a, b …:"},
		{protocol.KindScreenStream, map[string]any{"action": "stop", "sid": "s1"}, "screen_stream does not take sid:"},
		{protocol.KindDeskStream, map[string]any{"action": "start", "desk": "desk-a", "allow_site": []string{"https://a.example"}}, "desk.stream does not take allow_site: it takes action, allow_sites, desk, reason, task, title, up, visibility"},
		{protocol.KindDeskStream, map[string]any{"action": "stop", "force": true}, "desk.stream does not take force:"},
		{protocol.KindDeskStream, map[string]any{"action": "curtain", "up": true, "password": "s3cret"}, "desk.stream does not take password:"},
	} {
		r := e.computerCmd("u"+string(rune('0'+i)), c.kind, c.value, 10*time.Second)
		n, ok := r.(protocol.Nack)
		if !ok || n.FaultCode != protocol.FaultBadValue || !strings.Contains(n.Message, c.want) {
			t.Fatalf("%s %v: %#v, want bad_value %q", c.kind, c.value, r, c.want)
		}
		if strings.Contains(n.Message, "s3cret") || strings.Contains(n.Message, "a.example") || strings.Contains(n.Message, "\x1b") {
			t.Fatalf("a value or a raw control character was repeated: %q", n.Message)
		}
	}
	if st := e.node.Status().Screen.State; st != video.StateOff || whip.Packets.Load() != 0 {
		t.Fatalf("a refused command streamed: %q, %d packets", st, whip.Packets.Load())
	}
	// Plan 129: a live screen of one app is the computer plugin's unsupported, never the whole screen in its place. The
	// start rebuilt for the plugin would not carry app, so the core says it, before Live is asked or anything streams.
	if r := e.computerCmd("app", protocol.KindScreenStream, start(map[string]any{"app": "firefox"}), 10*time.Second); nackCode(r) != protocol.FaultUnsupported || !strings.Contains(r.(protocol.Nack).Message, "not here yet") {
		b, _ := json.Marshal(r)
		t.Fatalf("a screen_stream of one app, want unsupported: %s", b)
	}
	if st := e.node.Status().Screen.State; st != video.StateOff || whip.Packets.Load() != 0 {
		t.Fatalf("a screen_stream of one app streamed: %q, %d packets", st, whip.Packets.Load())
	}

	r := e.computerCmd("d1", protocol.KindScreenStream, start(map[string]any{"desk": "desk-gone"}), 20*time.Second)
	if c := nackCode(r); c != protocol.FaultNotReady {
		b, _ := json.Marshal(r)
		t.Fatalf("a desk that does not run, want the plugin's not_ready: %s", b)
	}
	if st := e.node.Status().Screen.State; st != video.StateOff {
		t.Fatalf("the person's own screen went live instead of the desk: %q", st)
	}
	if c := nackCode(e.computerCmd("d2", protocol.KindScreenStream, start(map[string]any{"desk": "Desk A"}), 10*time.Second)); c != protocol.FaultBadValue {
		t.Fatalf("a desk name that is none: %q", c)
	}
	// A desk given twice is refused before the plugin is asked: which one counts differs by decoder (this target's
	// struct keeps desk-gone, a caller's map the null, an older target neither).
	twice := json.RawMessage(`{"action":"start","desk":"desk-gone","desk":null,"whip_url":"` + url + `","publish_key":"ork_screen_test_key"}`)
	if r := e.computerCmd("d3", protocol.KindScreenStream, twice, 10*time.Second); nackCode(r) != protocol.FaultBadValue || !strings.Contains(r.(protocol.Nack).Message, "desk is given more than once") {
		b, _ := json.Marshal(r)
		t.Fatalf("a desk given twice: %s", b)
	}
	if st := e.node.Status().Screen.State; st != video.StateOff || whip.Packets.Load() != 0 {
		t.Fatalf("a desk given twice streamed: %q, %d packets", st, whip.Packets.Load())
	}
	// Every field Bot sends still gets through: desk main is the person's own screen.
	d := dataOf(t, e.computerCmd("ok", protocol.KindScreenStream, start(map[string]any{"seconds": 60, "fps": 2, "desk": "main"}), 20*time.Second))
	if d["streaming"] != true {
		t.Fatalf("%+v", d)
	}
	dataOf(t, e.computerCmd("ok-stop", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
}

// A desk's live screen is that desk's: the core passes the desk to the plugin (a desk that does not run is refused,
// never shown as the person's own screen). take and give (plan item 22) reach the plugin with the desk they name, and
// never from another machine's grant.
func TestScreenStreamShowsTheDeskItNamesAndTakesItOver(t *testing.T) {
	e := startScreenNode(t, "trusted")
	_, url := screenWHIP(t)
	r := e.computerCmd("d1", protocol.KindScreenStream, map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key", "desk": "desk-gone"}, 20*time.Second)
	if c := nackCode(r); c != protocol.FaultNotReady {
		t.Fatalf("a desk that does not run: %#v", r)
	}
	if st := e.node.Status().Screen.State; st != video.StateOff {
		t.Fatalf("the person's own screen went live instead: %q", st)
	}
	r = e.computerCmd("d2", protocol.KindScreenStream, map[string]any{"action": "take", "desk": "desk-a"}, 10*time.Second)
	if n, ok := r.(protocol.Nack); !ok || n.FaultCode != protocol.FaultNotReady || !strings.Contains(n.Message, "live screen") {
		t.Fatalf("take with no live screen of that desk: %#v", r)
	}
	if d := dataOf(t, e.computerCmd("d3", protocol.KindScreenStream, map[string]any{"action": "give", "desk": "desk-a"}, 10*time.Second)); d["held"] != false || d["given"] != false {
		t.Fatalf("give: %+v", d)
	}
	for i, v := range []map[string]any{{"action": "take"}, {"action": "take", "desk": "main"}, {"action": "give", "desk": "../desk"}} {
		if c := nackCode(e.computerCmd("d"+string(rune('4'+i)), protocol.KindScreenStream, v, 10*time.Second)); c != protocol.FaultBadValue {
			t.Fatalf("%v: %q", v, c)
		}
	}
	b, _ := json.Marshal(map[string]any{"action": "give", "desk": "desk-a"})
	if err := e.conn.Command(protocol.Command{ID: "d9", Kind: protocol.KindScreenStream, Value: b, Operator: &protocol.Operator{Subject: "lnk_peer", Role: "machine"}}, 20000); err != nil {
		t.Fatal(err)
	}
	if r, err := e.conn.Reply("d9", 10*time.Second); err != nil || nackCode(r) != protocol.FaultNotAllowed {
		t.Fatalf("another machine gave a desk back: %#v %v", r, err)
	}
}

// Another machine's grant never ends or replaces a live screen the person took a desk over from (plan item 22): the
// hold ends with that live screen, and the desk would be the grant's agent's again. The core marks a grant's start and
// stop for the plugin (by machine), which alone knows the hold, and stops publishing only once the plugin agreed. Here
// a stand-in plugin answers as the computer plugin does while a desk is held; the person's own stop still ends it.
func TestScreenStreamFromAGrantNeverEndsALiveScreenADeskIsHeldFrom(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	root, _ := filepath.Abs("../..")
	record := filepath.Join(t.TempDir(), "screen.jsonl")
	e := startWithPlugin(t, nil, true, &config.PluginConfig{Name: "screenheld",
		Command: []string{py, filepath.Join(root, "internal/agent/testdata/screen_held_plugin.py")},
		Config:  map[string]any{"record": record}})
	_, url := screenWHIP(t)
	send := func(id string, v map[string]any, op *protocol.Operator) protocol.Message {
		t.Helper()
		b, _ := json.Marshal(v)
		if err := e.conn.Command(protocol.Command{ID: id, Kind: protocol.KindScreenStream, Value: b, Operator: op}, 20000); err != nil {
			t.Fatal(err)
		}
		r, err := e.conn.Reply(id, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	start := map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60, "desk": "desk-a"}
	if d := dataOf(t, send("g1", start, nil)); d["streaming"] != true {
		t.Fatalf("the person's own start: %+v", d)
	}
	running := func() *screenStream {
		e.node.screen.mu.Lock()
		defer e.node.screen.mu.Unlock()
		return e.node.screen.cur
	}
	person := running()
	if person == nil {
		t.Fatal("the person's live screen does not run")
	}
	machine := &protocol.Operator{Subject: "lnk_peer", Role: "machine"}
	for i, v := range []map[string]any{{"action": "stop"}, start} {
		r := send("g"+string(rune('2'+i)), v, machine)
		if n, ok := r.(protocol.Nack); !ok || n.FaultCode != protocol.FaultNotAllowed {
			t.Fatalf("a grant's %v of a live screen a desk is held from: %#v", v["action"], r)
		}
		if running() != person {
			t.Fatalf("a grant's refused %v ended or replaced the person's live screen", v["action"])
		}
	}
	if d := dataOf(t, send("g4", map[string]any{"action": "stop"}, nil)); d["stopped"] != true {
		t.Fatalf("the person's own stop: %+v", d)
	}
	if running() != nil {
		t.Fatal("the person's own stop left the live screen running")
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var by []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var got struct {
			ID    string `json:"id"`
			Value struct {
				By string `json:"by"`
			} `json:"value"`
		}
		if json.Unmarshal([]byte(line), &got) == nil {
			by = append(by, got.ID+":"+got.Value.By)
		}
	}
	// The person's own stop reaches the plugin after its answer (best effort): only the first three are certain here.
	if len(by) < 3 || strings.Join(by[:3], " ") != "g1: g2:machine g3:machine" {
		t.Fatalf("the plugin was not told which start and stop came from a grant: %q", by)
	}
}

// The live screen through ov-desk (Link v0.75): on an X11 session with ov-desk the plugin answers native and the core
// runs `ov-desk stream` itself. Here ov-desk is a fake that records its arguments and plays H.264 from the PCM encoder.
func TestScreenStreamRunsOvDeskOnAnX11Session(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("ov-desk captures X11 on Linux; the plugin offers it nowhere else")
	}
	bin := t.TempDir()
	enc, err := video.NewPCMEncoder(64, 48)
	if err != nil {
		t.Fatal(err)
	}
	var stream []byte
	f := video.NewFrame(64, 48)
	for i := 0; i < 30; i++ {
		video.DrawPattern(f, i)
		stream = append(stream, enc.Encode(f, true, nil)...)
	}
	h264 := filepath.Join(bin, "screen.h264")
	if err := os.WriteFile(h264, stream, 0o644); err != nil {
		t.Fatal(err)
	}
	argvFile := filepath.Join(bin, "argv")
	envFile := filepath.Join(bin, "xauth")
	// An ov-desk older than v0.77 knows no `publish` (exit 2): the core falls back to `stream` and its own publisher.
	fake := "#!/bin/sh\n[ \"$1\" = publish ] && exit 2\necho \"$@\" > '" + argvFile + "'\necho \"$XAUTHORITY\" > '" + envFile + "'\n" +
		"n=0\nwhile [ $n -lt 300 ]; do cat '" + h264 + "'; sleep 0.1; n=$((n+1)); done\n"
	exe := filepath.Join(bin, "ov-desk")
	if err := os.WriteFile(exe, []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	e, _ := startComputerWith(t, "observe", func(pc *config.PluginConfig, o *Options) {
		pc.Env["DISPLAY"] = ":99"
		pc.Env["XAUTHORITY"] = "/run/user/1000/xauth-test"
		pc.Env["OPENVIBE_DESK_EXE"] = exe
		delete(pc.Env, "WAYLAND_DISPLAY")
		pc.Config["notify"] = false
		o.VideoLoopback = true
	})
	whip, url := screenWHIP(t)
	d := dataOf(t, e.computerCmd("n1", protocol.KindScreenStream, map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60, "fps": 2}, 20*time.Second))
	if d["streaming"] != true || d["native"] != true || d["fps"] != float64(ScreenNativeFPS) {
		t.Fatalf("not the native screen: %+v", d)
	}
	deadline := time.Now().Add(20 * time.Second)
	for whip.Packets.Load() < 10 {
		if time.Now().After(deadline) {
			t.Fatalf("no screen video from ov-desk: %+v", e.node.Status().Screen)
		}
		time.Sleep(50 * time.Millisecond)
	}
	got, _ := os.ReadFile(argvFile)
	if want := "stream -display :99 -fps 15 -max-width 1600 -kbps 2500"; string(got) != want+"\n" {
		t.Fatalf("ov-desk ran with %q, want %q", got, want)
	}
	if x, _ := os.ReadFile(envFile); string(x) != "/run/user/1000/xauth-test\n" {
		t.Fatalf("XAUTHORITY %q", x)
	}
	if stop := dataOf(t, e.computerCmd("n2", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second)); stop["stopped"] != true {
		t.Fatalf("%+v", stop)
	}
}

func TestScreenNativeRunsOnlyOvDeskOnAnXDisplay(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "ov-desk")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "sh")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		n  *screenNative
		ok bool
	}{
		{&screenNative{Exe: exe, Display: ":0"}, true},
		{&screenNative{Exe: exe, Display: "localhost:10.0", XAuthority: "/home/a/.Xauthority"}, true},
		{nil, false},
		{&screenNative{Exe: "ov-desk", Display: ":0"}, false},
		{&screenNative{Exe: other, Display: ":0"}, false},
		{&screenNative{Exe: filepath.Join(dir, "none", "ov-desk"), Display: ":0"}, false},
		{&screenNative{Exe: exe, Display: ":0; rm -rf /"}, false},
		{&screenNative{Exe: exe, Display: ":0", XAuthority: "relative"}, false},
	} {
		argv, _, err := c.n.command(15, config.ScreenConfig{})
		if (err == nil) != c.ok {
			t.Fatalf("%+v: err %v", c.n, err)
		}
		if c.ok && (argv[0] != exe || argv[1] != "stream") {
			t.Fatalf("argv %q", argv)
		}
	}
}

// Plan 306: -skip-still reaches ov-desk, for stream and publish alike, only when this machine's screen.skip_still is
// on; off (the default) the command is what it was.
func TestScreenNativeSkipStillOnlyWhenTheSettingIsOn(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "ov-desk")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	n := &screenNative{Exe: exe, Display: ":0"}
	if (config.Config{}).Screen.SkipStill {
		t.Fatal("screen.skip_still is on by default")
	}
	for _, on := range []bool{false, true} {
		argv, _, err := n.command(15, config.ScreenConfig{SkipStill: on})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range [][]string{argv, publishArgv(argv, "https://live.example/whip")} {
			if got := strings.Contains(strings.Join(a, " "), "-skip-still"); got != on {
				t.Fatalf("setting %v: %q", on, a)
			}
		}
	}
}

// The same through a running Link: with screen.skip_still on in its config, the core starts ov-desk publish, and the
// stream it falls back to, with -skip-still.
func TestScreenStreamPassesSkipStillWhenSet(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("ov-desk captures X11 on Linux; the plugin offers it nowhere else")
	}
	bin := t.TempDir()
	argvFile := filepath.Join(bin, "argv")
	fake := "#!/bin/sh\necho \"$@\" >> '" + argvFile + "'\n[ \"$1\" = publish ] && exit 2\nexec sleep 30\n"
	exe := filepath.Join(bin, "ov-desk")
	if err := os.WriteFile(exe, []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	e, _ := startComputerWith(t, "observe", func(pc *config.PluginConfig, o *Options) {
		pc.Env["DISPLAY"] = ":99"
		pc.Env["OPENVIBE_DESK_EXE"] = exe
		delete(pc.Env, "WAYLAND_DISPLAY")
		pc.Config["notify"] = false
		o.VideoLoopback = true
		o.Config.Screen.SkipStill = true
	})
	_, url := screenWHIP(t)
	if d := dataOf(t, e.computerCmd("n1", protocol.KindScreenStream, map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second)); d["native"] != true {
		t.Fatalf("not the native screen: %+v", d)
	}
	want := []string{
		"publish -whip " + url + " -display :99 -fps 15 -max-width 1600 -kbps 2500 -skip-still",
		"stream -display :99 -fps 15 -max-width 1600 -kbps 2500 -skip-still",
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		got, _ := os.ReadFile(argvFile)
		lines := strings.Split(strings.TrimSpace(string(got)), "\n")
		if len(lines) >= 2 {
			if lines[0] != want[0] || lines[1] != want[1] {
				t.Fatalf("ov-desk ran with %q, want %q", lines, want)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ov-desk ran with %q", got)
		}
		time.Sleep(50 * time.Millisecond)
	}
	dataOf(t, e.computerCmd("n2", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
}

// Plan 306: with this machine's screen.encoder set to vaapi, the core starts ov-desk publish, and the stream it falls
// back to, with -encoder vaapi; unset (every config made before the setting), neither gets it.
func TestScreenStreamPassesTheLocalEncoderToOvDesk(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("ov-desk captures X11 on Linux; the plugin offers it nowhere else")
	}
	for _, encoder := range []string{"", "vaapi"} {
		bin := t.TempDir()
		argvFile := filepath.Join(bin, "argv")
		fake := "#!/bin/sh\necho \"$@\" >> '" + argvFile + "'\n[ \"$1\" = publish ] && exit 2\nexec sleep 30\n"
		exe := filepath.Join(bin, "ov-desk")
		if err := os.WriteFile(exe, []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		e, _ := startComputerWith(t, "observe", func(pc *config.PluginConfig, o *Options) {
			pc.Env["DISPLAY"] = ":99"
			pc.Env["OPENVIBE_DESK_EXE"] = exe
			delete(pc.Env, "WAYLAND_DISPLAY")
			pc.Config["notify"] = false
			o.VideoLoopback = true
			o.Config.Screen.Encoder = encoder
		})
		_, url := screenWHIP(t)
		if d := dataOf(t, e.computerCmd("n1", protocol.KindScreenStream, map[string]any{"action": "start", "whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second)); d["native"] != true {
			t.Fatalf("not the native screen: %+v", d)
		}
		tail := ""
		if encoder == "vaapi" {
			tail = " -encoder vaapi"
		}
		want := []string{
			"publish -whip " + url + " -display :99 -fps 15 -max-width 1600 -kbps 2500" + tail,
			"stream -display :99 -fps 15 -max-width 1600 -kbps 2500" + tail,
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			got, _ := os.ReadFile(argvFile)
			if lines := strings.Split(strings.TrimSpace(string(got)), "\n"); len(lines) >= 2 {
				if lines[0] != want[0] || lines[1] != want[1] {
					t.Fatalf("encoder %q: ov-desk ran with %q, want %q", encoder, lines, want)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("encoder %q: ov-desk ran with %q", encoder, got)
			}
			time.Sleep(50 * time.Millisecond)
		}
		dataOf(t, e.computerCmd("n2", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
	}
}

// Both plan 306 settings together: ov-desk gets -skip-still and -encoder vaapi, for stream and publish alike, and
// screen.encoder alone adds only -encoder vaapi.
func TestScreenNativeSkipStillAndEncoderTogether(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "ov-desk")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	n := &screenNative{Exe: exe, Display: ":0"}
	for screen, tail := range map[config.ScreenConfig]string{
		{SkipStill: true, Encoder: "vaapi"}: " -skip-still -encoder vaapi",
		{Encoder: "vaapi"}:                  " -encoder vaapi",
		{Encoder: "openh264"}:               "",
	} {
		argv, _, err := n.command(15, screen)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Join(argv[1:], " "), "stream -display :0 -fps 15 -max-width 1600 -kbps 2500"+tail; got != want {
			t.Fatalf("%+v: %q, want %q", screen, got, want)
		}
		if got, want := strings.Join(publishArgv(argv, "https://live.example/whip")[1:], " "), "publish -whip https://live.example/whip -display :0 -fps 15 -max-width 1600 -kbps 2500"+tail; got != want {
			t.Fatalf("%+v: %q, want %q", screen, got, want)
		}
	}
}
