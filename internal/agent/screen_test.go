//go:build !windows

package agent

import (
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
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/mcp"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/video"
)

// startScreenNode runs the real computer plugin with a fake `grim` (a Wayland session) that copies a real JPEG to the
// file it is given, so the screen stream has frames without a display; video may use loopback.
func startScreenNode(t *testing.T, level string) *env {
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

// A screen_stream start that names a desk streams that desk, never the target's main screen (plan item 22): a desk that
// does not run is refused, and machine_use_details says so, offers desk for it and never offers take or give.
func TestScreenStreamStreamsTheDeskItNamesAsTheDetailsSay(t *testing.T) {
	d, err := mcp.Describe("screen", "screen_stream")
	if err != nil {
		t.Fatal(err)
	}
	props, _ := d.Actions[0].Data["properties"].(map[string]any)
	if _, ok := props["desk"]; !ok {
		t.Fatalf("the screen_stream details do not offer the desk the target streams: %v", props)
	}
	if actions, _ := json.Marshal(props["action"]); strings.Contains(string(actions), "take") || strings.Contains(string(actions), "give") {
		t.Fatalf("the screen_stream details offer take or give to a grant: %s", actions)
	}
	policy := strings.Join(d.Actions[0].Policy, " ")
	for _, want := range []string{"never the main screen instead", "take and give", "not machine_use actions"} {
		if !strings.Contains(policy, want) {
			t.Fatalf("the screen_stream details do not say %q: %v", want, d.Actions[0].Policy)
		}
	}
	if strings.Contains(policy, "always streams the target's main screen") {
		t.Fatalf("the screen_stream details still say a desk is ignored: %v", d.Actions[0].Policy)
	}

	e := startScreenNode(t, "observe")
	_, url := screenWHIP(t)
	// The private desk is not running: neither a picture nor a stream of it is given, and the stream is not the main
	// screen in its place.
	if c := nackCode(e.computerCmd("d1", protocol.KindScreen, map[string]any{"desk": "private"}, 10*time.Second)); c != protocol.FaultNotReady {
		t.Fatalf("screen of a private desk that is not running: %q", c)
	}
	if c := nackCode(e.computerCmd("d2", protocol.KindScreenStream, map[string]any{"action": "start", "desk": "private",
		"whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second)); c != protocol.FaultNotReady {
		t.Fatalf("stream of a private desk that is not running: %q", c)
	}
	if st := e.node.Status().Screen.State; st != video.StateOff {
		t.Fatalf("a refused desk stream left the screen %q", st)
	}
	// desk main is the target's own screen.
	got := dataOf(t, e.computerCmd("d3", protocol.KindScreenStream, map[string]any{"action": "start", "desk": "main",
		"whip_url": url, "publish_key": "ork_screen_test_key", "seconds": 60}, 20*time.Second))
	if got["streaming"] != true {
		t.Fatalf("%+v", got)
	}
	dataOf(t, e.computerCmd("d4", protocol.KindScreenStream, map[string]any{"action": "stop"}, 10*time.Second))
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
