//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/fakebot"
	"github.com/OpenVibers/OpenVibe.Link/internal/link"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// TestVoiceEndToEnd runs the real voice plugin (its file engine stands in for the microphone) under a Agent paired with
// the fake Bot: nothing goes to Bot until the owner's config turns voice on; then only what follows the call word goes,
// as a voice_ask frame (never as a telemetry event), and Bot's answer reaches the plugin, which speaks it.
func TestVoiceEndToEnd(t *testing.T) {
	e, appendLine, said := startVoice(t)
	srv := e.srv

	// Voice off (the first config did not say voice): the plugin is not listening, nothing reaches Bot.
	appendLine("hey vibe are you there")
	if _, err := e.conn.Expect(protocol.TypeVoiceAsk, 700*time.Millisecond, nil); err == nil {
		t.Fatal("a voice_ask while voice is off")
	}

	// The owner turns voice on: the core passes it to the plugin, which listens for the call word.
	on := srv.Config
	on.Voice, on.CallWord = true, "hey desk"
	if err := e.conn.Send(on); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	appendLine("so anyway the meeting ran long")
	appendLine("Hey desk, what is on my calendar this afternoon?")
	f, err := e.conn.Expect(protocol.TypeVoiceAsk, 10*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	ask := f.Msg.(protocol.VoiceAsk)
	if ask.Text != "what is on my calendar this afternoon" || !strings.HasPrefix(ask.ID, "va-") {
		t.Fatalf("voice_ask %+v", ask)
	}
	for _, fr := range e.conn.Frames() {
		if tel, ok := fr.Msg.(protocol.Telemetry); ok {
			for _, ev := range tel.Events {
				if ev.Name == "voice_ask" {
					t.Fatal("the question went out as a telemetry event")
				}
			}
		}
		if fr.Type == protocol.TypeVoiceAsk && strings.Contains(string(mustJSON(fr.Msg)), "meeting") {
			t.Fatal("what was not for Vibe left the machine")
		}
	}

	// Bot answers working, then with Vibe's answer: the plugin speaks the answer, not the working line.
	if err := e.conn.Send(protocol.VoiceAnswer{ID: ask.ID, State: "working", Text: "On it."}); err != nil {
		t.Fatal(err)
	}
	if err := e.conn.Send(protocol.VoiceAnswer{ID: ask.ID, State: "answered", Text: "A call at three, nothing after four.", URL: "https://openvibe.chat/vibe/v-0123456789ab"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(said)
		if string(b) == "A call at three, nothing after four." {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("spoken %q", string(b))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestVoiceStopAndSwitchAreTruthful: `openvibe-link stop` closes the microphone and keeps the machine quiet (no
// question leaves, a late answer is not spoken), resume opens it again while the owner's switch is on, and a question
// already on its way when the switch goes off or the stop is pressed is dropped by the core right before it would leave.
func TestVoiceStopAndSwitchAreTruthful(t *testing.T) {
	e, appendLine, said := startVoice(t)
	on := e.srv.Config
	on.Voice, on.CallWord = true, "hey desk"
	if err := e.conn.Send(on); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	appendLine("hey desk how long is the drive home")
	f, err := e.conn.Expect(protocol.TypeVoiceAsk, 10*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	waiting := f.Msg.(protocol.VoiceAsk)
	if got := e.node.Status().Voice; got != "set to listen for “hey desk”" {
		t.Fatalf("local voice status = %q", got)
	}
	noAsk := func(why string) {
		t.Helper()
		if f, err := e.conn.Expect(protocol.TypeVoiceAsk, 700*time.Millisecond, nil); err == nil {
			t.Fatalf("%s: %+v left the machine", why, f.Msg)
		}
	}

	// The person stops the machine: nothing heard goes, a question already on its way does not, the late answer is quiet.
	e.ctl("stop")
	e.expectEstopState(true, true)
	if got := e.node.Status().Voice; got != "paused by stop" {
		t.Fatalf("local voice status = %q", got)
	}
	appendLine("hey desk are you still listening")
	noAsk("stopped: the microphone")
	e.node.voiceAsk("voice", map[string]any{"id": "va-inflight", "text": "heard just before the stop"})
	noAsk("stopped: a question on its way")
	if err := e.conn.Send(protocol.VoiceAnswer{ID: waiting.ID, State: "answered", Text: "About twenty minutes."}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if b, _ := os.ReadFile(said); len(b) > 0 {
		t.Fatalf("spoken after the stop: %q", b)
	}

	// Resume: the owner's switch is still on, so the call word works again.
	e.ctl("resume")
	e.expectEstopState(false, false)
	time.Sleep(400 * time.Millisecond)
	appendLine("hey desk what time is it")
	if _, err := e.conn.Expect(protocol.TypeVoiceAsk, 10*time.Second, func(m protocol.Message) bool {
		return m.(protocol.VoiceAsk).Text == "what time is it"
	}); err != nil {
		t.Fatalf("after resume: %v", err)
	}

	// The owner turns voice off: a question already on its way is dropped too.
	off := on
	off.Voice = false
	if err := e.conn.Send(off); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for e.node.voiceAllowed() {
		if time.Now().After(deadline) {
			t.Fatal("the switch never reached the core")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := e.node.Status().Voice; got != "off" {
		t.Fatalf("local voice status = %q", got)
	}
	e.node.voiceAsk("voice", map[string]any{"id": "va-late", "text": "heard just before the switch"})
	noAsk("switched off: a question on its way")
}

// TestVoiceAnswerFromBeforeAStopOrTheSwitchIsNeverSpoken: a question asked before `openvibe-link stop`, or before the
// owner turned voice off, is over for this machine. Its answer arriving after the resume, or after the switch is on
// again, stays in the person's chat and is not spoken; a question asked afterwards is.
func TestVoiceAnswerFromBeforeAStopOrTheSwitchIsNeverSpoken(t *testing.T) {
	e, _, said := startVoice(t)
	on := e.srv.Config
	on.Voice, on.CallWord = true, "hey desk"
	off := on
	off.Voice = false
	setVoice := func(c protocol.Config) {
		t.Helper()
		if err := e.conn.Send(c); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for e.node.voiceAllowed() != c.Voice {
			if time.Now().After(deadline) {
				t.Fatalf("the switch (%v) never reached the core", c.Voice)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	ask := func(id string) {
		t.Helper()
		e.node.voiceAsk("voice", map[string]any{"id": id, "text": "a question " + id})
		if _, err := e.conn.Expect(protocol.TypeVoiceAsk, 5*time.Second, func(m protocol.Message) bool {
			return m.(protocol.VoiceAsk).ID == id
		}); err != nil {
			t.Fatalf("%s did not leave: %v", id, err)
		}
	}
	answer := func(id, text string) {
		t.Helper()
		if err := e.conn.Send(protocol.VoiceAnswer{ID: id, State: "answered", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	setVoice(on)

	// Asked, then stopped and resumed before the answer came.
	ask("va-before-stop")
	e.ctl("stop")
	e.expectEstopState(true, true)
	e.ctl("resume")
	e.expectEstopState(false, false)
	answer("va-before-stop", "Asked before the stop. ")

	// Asked, then the owner turned voice off and on again before the answer came.
	ask("va-before-off")
	setVoice(off)
	setVoice(on)
	answer("va-before-off", "Asked before the switch. ")

	// A question asked now is answered aloud; the answers above, sent before it, would have been spoken first.
	ask("va-now")
	answer("va-now", "Asked now.")
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(said)
		if strings.Contains(string(b), "Asked now.") {
			if string(b) != "Asked now." {
				t.Fatalf("spoken %q: an answer to a question from before the stop or the switch", b)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("spoken %q", b)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// startVoice runs the real voice plugin (its file engine) under an Agent paired with the fake Bot, voice still off. It
// returns the env, a way to make the plugin hear a line, and the file the plugin speaks answers into.
func startVoice(t *testing.T) (*env, func(string), string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("end-to-end tests run on unix")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	root, _ := filepath.Abs("../..")
	// Short, not t.TempDir(): that path carries the test's name, and on macOS the control socket in it would pass the
	// 104-byte limit, so the Agent could not start and never connected.
	home, err := os.MkdirTemp("", "ovv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	heard := filepath.Join(home, "heard.txt")
	said := filepath.Join(home, "said.txt")
	paths := config.HomePaths(home)
	srv := fakebot.New()
	t.Cleanup(srv.Close)
	srv.Config = protocol.Config{HeartbeatMS: 100, Limits: protocol.Limits{MaxCommandMS: 1000}, AllowedCommands: []string{protocol.KindHalt}}
	srv.AddCode("VOICE234")
	creds, err := link.Pair(context.Background(), nil, srv.URL(), protocol.PairRequest{Code: "VOICE234", AgentVersion: "test", DeviceKind: "onboard", Drivers: []string{"voice"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Python = py
	cfg.Plugins = []config.PluginConfig{{Name: "voice", Config: map[string]any{"engine": "file", "heard_file": heard, "notify": false,
		"speak": []string{"sh", "-c", `cat >> "$0"`, said}},
		Env: map[string]string{"PYTHONPATH": filepath.Join(root, "plugins/sdk") + string(os.PathListSeparator) + filepath.Join(root, "plugins/voice")}}}
	cfg.Video = config.VideoConfig{Source: "off"}
	n, err := New(Options{Config: cfg, Paths: paths, Creds: creds, Version: "test", HeartbeatInterval: 100 * time.Millisecond,
		LinkBackoffMin: 50 * time.Millisecond, LatchPoll: 50 * time.Millisecond, Log: testLog()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { n.Run(ctx); close(done) }()
	e := &env{t: t, srv: srv, node: n, paths: paths, cancel: cancel, done: done}
	t.Cleanup(e.stop)
	e.conn = e.nextConn()
	if _, err := e.conn.Expect(protocol.TypeStatus, 20*time.Second, func(m protocol.Message) bool {
		s := m.(protocol.Status)
		return len(s.Drivers) == 1 && s.Drivers[0].State == plugins.StateReady
	}); err != nil {
		t.Fatal(err)
	}
	appendLine := func(s string) {
		f, err := os.OpenFile(heard, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(s + "\n")
		f.Close()
	}
	return e, appendLine, said
}
