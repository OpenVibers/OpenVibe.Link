//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
)

// startComputer runs a Agent with only the real Python computer plugin at the given control level, its roots the one
// folder it returns, against the fake Bot.
func startComputer(t *testing.T, level string) (*env, string) {
	t.Helper()
	return startComputerWith(t, level, nil)
}

// startComputerWith is startComputer with tweak applied to the plugin's config and the Agent's options before it starts.
func startComputerWith(t *testing.T, level string, tweak func(*config.PluginConfig, *Options)) (*env, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("end-to-end tests run on unix")
	}
	if os.Geteuid() == 0 {
		t.Skip("the computer plugin never runs as root")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	root, _ := filepath.Abs("../..")
	home, err := os.MkdirTemp("", "ovc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "readme.txt"), []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := config.HomePaths(home)
	srv := fakebot.New()
	t.Cleanup(srv.Close)
	srv.Config = protocol.Config{HeartbeatMS: 100, Limits: protocol.Limits{MaxSpeed: f64(0.5), MaxTurn: f64(0.4), MaxCommandMS: 1000},
		AllowedCommands: append([]string(nil), protocol.Kinds...)}
	srv.AddCode("TEST2345")
	creds, err := link.Pair(context.Background(), nil, srv.URL(), protocol.PairRequest{Code: "TEST2345", AgentVersion: "test",
		DeviceKind: "onboard", Drivers: []string{"computer"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Python = py
	cfg.Plugins = []config.PluginConfig{{Name: "computer", Config: map[string]any{"level": level, "roots": []string{work}, "timeout_s": 20},
		Env: map[string]string{"PYTHONPATH": filepath.Join(root, "plugins/sdk") + string(os.PathListSeparator) + filepath.Join(root, "plugins/computer")}}}
	cfg.Video = config.VideoConfig{Source: "off"}
	opt := Options{Config: cfg, Paths: paths, Creds: creds, Version: "test", HeartbeatInterval: 100 * time.Millisecond,
		LinkBackoffMin: 50 * time.Millisecond, LatchPoll: 50 * time.Millisecond, Log: testLog()}
	if tweak != nil {
		tweak(&opt.Config.Plugins[0], &opt)
	}
	n, err := New(opt)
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
		if os.Getenv("OV_DEBUG") != "" {
			b, _ := json.Marshal(s.Drivers)
			t.Logf("status drivers %s", b)
		}
		return len(s.Drivers) == 1 && s.Drivers[0].State == plugins.StateReady
	}); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(work)
	return e, real
}

// computerCmd sends a computer command with a 20 s deadline and returns its reply (waiting up to wait).
func (e *env) computerCmd(id, kind string, value any, wait time.Duration) protocol.Message {
	e.t.Helper()
	b, _ := json.Marshal(value)
	if err := e.conn.Command(protocol.Command{ID: id, Kind: kind, Value: b}, 20000); err != nil {
		e.t.Fatal(err)
	}
	r, err := e.conn.Reply(id, wait)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func testLog() *slog.Logger {
	if os.Getenv("OV_DEBUG") != "" {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func dataOf(t *testing.T, m protocol.Message) map[string]any {
	t.Helper()
	a, ok := m.(protocol.AckData)
	if !ok {
		t.Fatalf("want an ack with data, got %#v", m)
	}
	var d map[string]any
	if err := json.Unmarshal(a.Data, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func nackOf(t *testing.T, m protocol.Message) protocol.Nack {
	t.Helper()
	nk, ok := m.(protocol.Nack)
	if !ok {
		t.Fatalf("want a nack, got %#v", m)
	}
	return nk
}

func TestComputerTrustedRunsAndAnswersWithData(t *testing.T) {
	e, work := startComputer(t, "trusted")
	d := dataOf(t, e.computerCmd("x1", protocol.KindExec, map[string]any{"argv": []string{"python3", "-c", "import os; print(os.getcwd())"}}, 15*time.Second))
	if strings.TrimSpace(d["stdout"].(string)) != work || d["exit_code"].(float64) != 0 {
		t.Fatalf("exec: %v", d)
	}
	d = dataOf(t, e.computerCmd("x2", protocol.KindFS, map[string]any{"op": "list", "path": work}, 5*time.Second))
	if entries := d["entries"].([]any); len(entries) != 1 || entries[0].(map[string]any)["name"] != "readme.txt" {
		t.Fatalf("list: %v", d)
	}
	if nk := nackOf(t, e.computerCmd("x3", protocol.KindFS, map[string]any{"op": "read", "path": "/etc/hostname"}, 5*time.Second)); nk.FaultCode != protocol.FaultNotAllowed {
		t.Fatalf("outside the roots: %+v", nk)
	}
	if nk := nackOf(t, e.computerCmd("x4", protocol.KindExec, "rm -rf /", 5*time.Second)); nk.FaultCode != protocol.FaultBadValue {
		t.Fatalf("a value that is not an object: %+v", nk)
	}
}

func TestComputerAskWaitsForTheOwnerOnTheMachine(t *testing.T) {
	e, _ := startComputer(t, "ask")
	b, _ := json.Marshal(map[string]any{"argv": []string{"echo", "approved"}})
	if err := e.conn.Command(protocol.Command{ID: "a1", Kind: protocol.KindExec, Value: b}, 20000); err != nil {
		t.Fatal(err)
	}
	var list []Approval
	deadline := time.Now().Add(10 * time.Second)
	for len(list) == 0 && time.Now().Before(deadline) {
		r, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdApprovals}, 2*time.Second)
		if err != nil || !r.OK {
			t.Fatal(err, r.Error)
		}
		_ = json.Unmarshal(r.Data, &list)
		if len(list) == 0 {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if len(list) != 1 || list[0].CommandID != "a1" || list[0].ID == "a1" || list[0].Kind != protocol.KindExec || !strings.Contains(list[0].Summary, "echo approved") {
		t.Fatalf("approvals: %+v", list)
	}
	if r, _ := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdApprove, ID: "nope"}, 2*time.Second); r.OK {
		t.Fatal("an unknown id was approved")
	}
	if r, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdApprove, ID: list[0].ID}, 2*time.Second); err != nil || !r.OK {
		t.Fatal(err, r.Error)
	}
	r, err := e.conn.Reply("a1", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if d := dataOf(t, r); d["stdout"] != "approved\n" {
		t.Fatalf("approved exec: %v", d)
	}
	if got := e.node.Approvals(); len(got) != 0 {
		t.Fatalf("still listed after its answer: %+v", got)
	}
	if err := e.conn.Command(protocol.Command{ID: "a2", Kind: protocol.KindExec, Value: b}, 20000); err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(deadline.Add(5*time.Second)) && len(e.node.Approvals()) == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	if r, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdDeny, ID: e.node.Approvals()[0].ID}, 2*time.Second); err != nil || !r.OK {
		t.Fatal(err, r.Error)
	}
	r, err = e.conn.Reply("a2", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if nk := nackOf(t, r); nk.FaultCode != protocol.FaultNotAllowed {
		t.Fatalf("denied: %+v", nk)
	}
}

// An approval is refused while the agent drives the mouse or keyboard and just after: an approved click must not be
// able to press another request's Approve button (in the tray or a notification). Deny always goes through.
func TestComputerApproveWaitsOutTheMouse(t *testing.T) {
	e, _ := startComputer(t, "ask")
	b, _ := json.Marshal(map[string]any{"argv": []string{"echo", "later"}})
	if err := e.conn.Command(protocol.Command{ID: "g1", Kind: protocol.KindExec, Value: b}, 20000); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && len(e.node.Approvals()) == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	e.node.mu.Lock()
	e.node.inputEnded = time.Now() // a click just ran
	e.node.mu.Unlock()
	r, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdApprove, ID: e.node.Approvals()[0].ID}, 2*time.Second)
	if err == nil || r.OK || !strings.Contains(r.Error, "mouse or keyboard") {
		t.Fatalf("approve right after a click: %+v %v", r, err)
	}
	if len(e.node.Approvals()) != 1 {
		t.Fatal("the refused approval no longer waits")
	}
	e.node.mu.Lock()
	e.node.inputs["i1"] = true // an input command in flight, not waiting for approval: it is running
	e.node.inputEnded = time.Now().Add(-InputGuard - time.Second)
	e.node.mu.Unlock()
	if r, _ := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdApprove, ID: e.node.Approvals()[0].ID}, 2*time.Second); r.OK {
		t.Fatal("approved while an input command runs")
	}
	e.node.mu.Lock()
	delete(e.node.inputs, "i1")
	e.node.mu.Unlock()
	if r, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdApprove, ID: e.node.Approvals()[0].ID}, 2*time.Second); err != nil || !r.OK {
		t.Fatal(err, r.Error)
	}
	if d := dataOf(t, func() protocol.Message {
		m, err := e.conn.Reply("g1", 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}()); d["stdout"] != "later\n" {
		t.Fatalf("approved exec: %v", d)
	}
	if err := e.conn.Command(protocol.Command{ID: "g2", Kind: protocol.KindExec, Value: b}, 20000); err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(deadline.Add(5*time.Second)) && len(e.node.Approvals()) == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	e.node.mu.Lock()
	e.node.inputEnded = time.Now()
	e.node.mu.Unlock()
	if r, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdDeny, ID: e.node.Approvals()[0].ID}, 2*time.Second); err != nil || !r.OK {
		t.Fatal("deny is never held back:", err, r.Error)
	}
}

// Copilot (Link automations step 2): an input the agent proposes waits in the approvals with Copilot (and Editable for
// typing) whatever the level; approve accepts it, deny skips it (an ack the agent may go on from), and `edit` types the
// person's text instead. The input tool is a stand-in that records what it was told, and DISPLAY names a display
// nobody serves: nothing here touches a real screen.
func TestComputerCopilotAcceptEditSkip(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("xdotool (Linux X11) and cliclick (macOS) are the input tools")
	}
	fake := t.TempDir()
	record := filepath.Join(fake, "input.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$OV_FAKE_INPUT_LOG\"\n"
	for _, name := range []string{"xdotool", "cliclick"} {
		if err := os.WriteFile(filepath.Join(fake, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e, _ := startComputerWith(t, "trusted", func(pc *config.PluginConfig, _ *Options) {
		pc.Config["notify"] = false
		pc.Config["person_quiet_ms"] = 0
		pc.Env["PATH"] = fake + string(os.PathListSeparator) + os.Getenv("PATH")
		pc.Env["DISPLAY"] = ":4097"
		pc.Env["WAYLAND_DISPLAY"] = ""
		pc.Env["OV_FAKE_INPUT_LOG"] = record
	})
	recorded := func() string { b, _ := os.ReadFile(record); return string(b) }
	propose := func(id string, value map[string]any) Approval {
		t.Helper()
		value["copilot"] = true
		b, _ := json.Marshal(value)
		if err := e.conn.Command(protocol.Command{ID: id, Kind: protocol.KindInput, Value: b}, 20000); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			for _, a := range e.node.Approvals() {
				if a.CommandID == id {
					return a
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s was not proposed", id)
		return Approval{}
	}
	call := func(req localctl.Request) localctl.Response {
		r, _ := localctl.Call(e.paths.SocketPath(), req, 2*time.Second) // a refusal is r.Error
		return r
	}
	reply := func(id string) protocol.Message {
		t.Helper()
		m, err := e.conn.Reply(id, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	// A click has no text to change; skipping it is no error, and nothing clicks.
	a := propose("cp1", map[string]any{"action": "click", "x": 10, "y": 20})
	if !a.Copilot || a.Editable || a.Summary != "Click at 10, 20" {
		t.Fatalf("click proposal: %+v", a)
	}
	if r := call(localctl.Request{Cmd: localctl.CmdEdit, ID: a.ID, Text: "x"}); r.OK || !strings.Contains(r.Error, "no text to change") {
		t.Fatalf("an edit of a click: %+v", r)
	}
	if r := call(localctl.Request{Cmd: localctl.CmdDeny, ID: a.ID}); !r.OK {
		t.Fatal(r.Error)
	}
	d := dataOf(t, reply("cp1"))
	if d["done"] != false || d["skipped"] != true || d["reason"] != "the person skipped this step" {
		t.Fatalf("skipped: %v", d)
	}
	if note, _ := d["outline"].(string); !strings.HasPrefix(note, "not drawn: ") {
		t.Fatalf("a display nobody serves: the answer says the outline was not drawn: %v", d)
	}
	if recorded() != "" {
		t.Fatal("a skipped step ran:", recorded())
	}

	// Accepted: the normal answer. A skipped step touched nothing, so the next one is taken at once.
	a = propose("cp2", map[string]any{"action": "key", "keys": "ctrl+s"})
	if r := call(localctl.Request{Cmd: localctl.CmdApprove, ID: a.ID}); !r.OK {
		t.Fatal("right after a skip:", r.Error)
	}
	if d := dataOf(t, reply("cp2")); d["done"] != true || d["action"] != "key" || len(d) != 2 {
		t.Fatalf("accepted: %v", d)
	}

	// Typing at trusted still waits for the person; their own text replaces the agent's. Right after the key ran, an
	// answer is not taken (its keystroke could be what answered): the person answers again a moment later.
	a = propose("cp3", map[string]any{"action": "type", "text": "hello"})
	if !a.Copilot || !a.Editable || a.Summary != "Type 'hello' into the focused field" {
		t.Fatalf("typing proposal: %+v", a)
	}
	if r := call(localctl.Request{Cmd: localctl.CmdEdit, ID: a.ID, Text: strings.Repeat("x", 2001)}); r.OK {
		t.Fatal("an edit longer than one input was taken")
	}
	edited := call(localctl.Request{Cmd: localctl.CmdEdit, ID: a.ID, Text: "bye"})
	if edited.OK || !strings.Contains(edited.Error, "mouse or keyboard") {
		t.Fatalf("an edit right after the key ran: %+v", edited)
	}
	deadline := time.Now().Add(InputGuard + 3*time.Second)
	for !edited.OK && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		edited = call(localctl.Request{Cmd: localctl.CmdEdit, ID: a.ID, Text: "bye"})
	}
	if !edited.OK {
		t.Fatal(edited.Error)
	}
	if d := dataOf(t, reply("cp3")); d["done"] != true || d["action"] != "type" || d["edited"] != true || len(d) != 3 {
		t.Fatalf("edited: %v", d)
	}
	if got := recorded(); !strings.Contains(got, "bye") || strings.Contains(got, "hello") {
		t.Fatalf("typed %q", got)
	}
}

// The tray says it is there on every poll; the core tells the computer plugin at most every trayRetell, and at once
// when the tray quits.
func TestComputerTrayPresenceReachesThePlugin(t *testing.T) {
	e, _ := startComputer(t, "ask")
	if r, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdTray, On: true}, 2*time.Second); err != nil || !r.OK {
		t.Fatal(err, r.Error)
	}
	e.node.mu.Lock()
	first := e.node.trayToldAt
	e.node.mu.Unlock()
	if first.IsZero() {
		t.Fatal("the tray's presence was not passed on")
	}
	_, _ = localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdTray, On: true}, 2*time.Second)
	e.node.mu.Lock()
	again := e.node.trayToldAt
	e.node.mu.Unlock()
	if !again.Equal(first) {
		t.Fatal("told again within trayRetell")
	}
	_, _ = localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdTray}, 2*time.Second)
	e.node.mu.Lock()
	off := e.node.trayToldAt
	e.node.mu.Unlock()
	if !off.IsZero() {
		t.Fatal("the tray quitting was not passed on")
	}
}

func TestComputerLocalStopLeavesObserveOnly(t *testing.T) {
	e, work := startComputer(t, "trusted")
	if r, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdStop}, 2*time.Second); err != nil || !r.OK {
		t.Fatal(err, r.Error)
	}
	if nk := nackOf(t, e.computerCmd("s1", protocol.KindExec, map[string]any{"argv": []string{"true"}}, 5*time.Second)); nk.FaultCode != protocol.FaultLocalStop {
		t.Fatalf("exec while stopped: %+v", nk)
	}
	if nk := nackOf(t, e.computerCmd("s2", protocol.KindFS, map[string]any{"op": "write", "path": filepath.Join(work, "x"), "content_b64": "eA=="}, 5*time.Second)); nk.FaultCode != protocol.FaultLocalStop {
		t.Fatalf("write while stopped: %+v", nk)
	}
	if nk := nackOf(t, e.computerCmd("s2i", protocol.KindInput, map[string]any{"action": "key", "keys": "Return"}, 5*time.Second)); nk.FaultCode != protocol.FaultLocalStop {
		t.Fatalf("input while stopped: %+v", nk)
	}
	if nk := nackOf(t, e.computerCmd("s2b", protocol.KindBrowser, map[string]any{"action": "open", "url": "https://example.org/"}, 5*time.Second)); nk.FaultCode != protocol.FaultLocalStop {
		t.Fatalf("browser open while stopped: %+v", nk)
	}
	if d := dataOf(t, e.computerCmd("s3", protocol.KindFS, map[string]any{"op": "stat", "path": work}, 5*time.Second)); d["type"] != "dir" {
		t.Fatalf("observing while stopped: %v", d)
	}
	if d := dataOf(t, e.computerCmd("s3p", protocol.KindProbe, map[string]any{"target": "tcp://127.0.0.1:1", "timeout_s": 2}, 10*time.Second)); d["open"] != false {
		t.Fatalf("a probe is read-only and runs while stopped: %v", d)
	}
	if nk := nackOf(t, e.computerCmd("s3q", protocol.KindProbe, map[string]any{"target": "http://1.1.1.1/"}, 10*time.Second)); nk.FaultCode != protocol.FaultNotAllowed {
		t.Fatalf("a public probe: %+v", nk)
	}
	if r, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdResume}, 2*time.Second); err != nil || !r.OK {
		t.Fatal(err, r.Error)
	}
	time.Sleep(200 * time.Millisecond) // the plugin hears the resume
	if d := dataOf(t, e.computerCmd("s4", protocol.KindExec, map[string]any{"argv": []string{"echo", "back"}}, 10*time.Second)); d["stdout"] != "back\n" {
		t.Fatalf("after resume: %v", d)
	}
}

func TestComputerKindsNeedTheComputerPlugin(t *testing.T) {
	e := start(t)
	if nk := nackOf(t, e.cmd(protocol.KindExec, `{"argv":["true"]}`, 5000)); nk.FaultCode != protocol.FaultUnsupported {
		t.Fatalf("exec without the computer plugin: %+v", nk)
	}
}

func TestComputerRemoteStopRequiresLocalResume(t *testing.T) {
	for _, level := range []string{"ask", "trusted", "full"} {
		t.Run(level, func(t *testing.T) {
			e, work := startComputer(t, level)
			e.node.Frame(protocol.Frame{Msg: protocol.Estop{Latched: true, By: "server"}})
			e.node.Frame(protocol.Frame{Msg: protocol.Estop{Latched: false, By: "server"}})
			e.node.applyConfig(protocol.Config{}) // absent estop_latched
			e.node.applyConfig(protocol.Config{EstopLatched: false})
			if st := e.node.latch.State(); !st.Computer || st.Remote {
				t.Fatalf("remote clear released computer: %+v", st)
			}
			e.conn.Close()
			e.conn = e.nextConn()
			e.stop()
			// Reopen exactly the same local config and persisted latch after a Agent restart.
			n, err := New(e.node.opt)
			if err != nil {
				t.Fatal(err)
			}
			e.node = n
			ctx, cancel := context.WithCancel(context.Background())
			e.cancel = cancel
			e.done = make(chan struct{})
			go func() { n.Run(ctx); close(e.done) }()
			e.conn = e.nextConn()
			if _, err := e.conn.Expect(protocol.TypeStatus, 20*time.Second, func(m protocol.Message) bool {
				s := m.(protocol.Status)
				return len(s.Drivers) > 0 && s.Drivers[0].State == plugins.StateReady
			}); err != nil {
				t.Fatal(err)
			}
			for i, c := range []struct {
				kind  string
				value any
			}{
				{"exec", map[string]any{"argv": []string{"echo", "bad"}}},
				{"fs", map[string]any{"op": "write", "path": filepath.Join(work, "bad"), "content_b64": "YmFk"}},
				{"input", map[string]any{"op": "key", "key": "a"}},
				{"browser", map[string]any{"op": "navigate", "url": "https://example.com"}},
				{"desk", map[string]any{"op": "create"}},
				{"screen_stream", map[string]any{"action": "start"}},
			} {
				r := e.computerCmd(fmt.Sprintf("stopped-%d", i), c.kind, c.value, 5*time.Second)
				if nk, ok := r.(protocol.Nack); !ok || (nk.FaultCode != protocol.FaultLocalStop && nk.FaultCode != protocol.FaultEstopped) {
					t.Fatalf("%s released: %#v", c.kind, r)
				}
			}
			if r := n.control(localctl.Request{Cmd: localctl.CmdResume}); !r.OK {
				t.Fatal(r)
			}
			if level == "ask" {
				b, _ := json.Marshal(map[string]any{"op": "write", "path": filepath.Join(work, "after"), "content_b64": "b2s="})
				if err := e.conn.Command(protocol.Command{ID: "after-resume", Kind: "fs", Value: b}, 20000); err != nil {
					t.Fatal(err)
				}
				deadline := time.Now().Add(5 * time.Second)
				for len(n.Approvals()) == 0 && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				if len(n.Approvals()) != 1 {
					t.Fatal("local resume did not restore ask")
				}
				if r := n.control(localctl.Request{Cmd: localctl.CmdApprove, ID: n.Approvals()[0].ID}); !r.OK {
					t.Fatal(r)
				}
				r, err := e.conn.Reply("after-resume", 5*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				dataOf(t, r)
				return
			}
			r := e.computerCmd("resumed", "fs", map[string]any{"op": "write", "path": filepath.Join(work, "after"), "content_b64": "b2s="}, 5*time.Second)
			dataOf(t, r)
		})
	}
}

func TestStopSaveFailureIsNotOK(t *testing.T) {
	e := start(t)
	if err := os.Mkdir(e.paths.LatchFile()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	r := e.node.control(localctl.Request{Cmd: localctl.CmdStop})
	if r.OK || !strings.Contains(r.Error, "could not be saved") {
		t.Fatalf("false durability acknowledgement: %+v", r)
	}
	if !e.node.latch.State().Local {
		t.Fatal("in-memory stop lost")
	}
	l, _ := safety.OpenLatch(e.paths.LatchFile())
	if l.State().Local {
		t.Fatal("fixture did not fail persistence")
	}
}

func TestComputerApprovalNonceSurvivesFloodReplay(t *testing.T) {
	e, _ := startComputer(t, "ask")
	e.node.dedup = safety.NewDedup(2, time.Minute)
	send := func(id, text string) {
		b, _ := json.Marshal(map[string]any{"argv": []string{"echo", text}})
		if err := e.conn.Command(protocol.Command{ID: id, Kind: "exec", Value: b}, 20000); err != nil {
			t.Fatal(err)
		}
	}
	send("original", "first")
	for deadline := time.Now().Add(5 * time.Second); len(e.node.Approvals()) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if len(e.node.Approvals()) != 1 {
		t.Fatal("no approval")
	}
	a := e.node.Approvals()[0]
	for _, id := range []string{"b", "c", "d", "e"} {
		e.computerCmd(id, "fs", map[string]any{"op": "list", "path": e.node.opt.Config.Plugins[0].Config["roots"].([]string)[0]}, 5*time.Second)
	}
	send("original", "replacement")
	if r := e.node.control(localctl.Request{Cmd: localctl.CmdApprove, ID: "original"}); r.OK {
		t.Fatal("cloud ID accepted as local approval")
	}
	if r := e.node.control(localctl.Request{Cmd: localctl.CmdApprove, ID: a.ID}); !r.OK {
		t.Fatal(r)
	}
	reply, err := e.conn.Reply("original", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if d := dataOf(t, reply); d["stdout"] != "first\n" {
		t.Fatalf("replacement ran: %v", d)
	}
	if r := e.node.control(localctl.Request{Cmd: localctl.CmdApprove, ID: a.ID}); r.OK {
		t.Fatal("old nonce reused")
	}
}

// A latched stop holds the computer plugin's requests too: Approve, Accept and an edit are refused at once, whether or
// not the plugin has denied the request yet, and Deny still goes.
func TestComputerApproveHeldByALatchedStop(t *testing.T) {
	e, _ := startComputer(t, "ask")
	b, _ := json.Marshal(map[string]any{"argv": []string{"echo", "held"}})
	if err := e.conn.Command(protocol.Command{ID: "h1", Kind: protocol.KindExec, Value: b}, 20000); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && len(e.node.Approvals()) == 0; {
		time.Sleep(20 * time.Millisecond)
	}
	if len(e.node.Approvals()) != 1 {
		t.Fatal("no approval")
	}
	a := e.node.Approvals()[0]
	if _, err := e.node.latch.SetLocalWith("a stop pressed while it waited"); err != nil {
		t.Fatal(err)
	}
	for _, r := range []localctl.Request{{Cmd: localctl.CmdApprove, ID: a.ID}, {Cmd: localctl.CmdEdit, ID: a.ID, Text: "x"}} {
		if got := e.node.control(r); got.OK || got.Error != errStoppedApprove.Error() {
			t.Fatalf("%s while stopped: %+v", r.Cmd, got)
		}
	}
	if got := e.node.control(localctl.Request{Cmd: localctl.CmdDeny, ID: a.ID}); !got.OK && !strings.Contains(got.Error, "waits for approval") {
		t.Fatalf("deny while stopped: %+v", got)
	}
	if reply, err := e.conn.Reply("h1", 10*time.Second); err != nil {
		t.Fatal(err)
	} else if _, ran := reply.(protocol.AckData); ran {
		t.Fatalf("the held request ran: %+v", reply)
	}
}

// A desktop command runs once. A repeat of its id while its deadline is ahead gets the first answer, even after a
// flood of later commands has filled the cache. Once its answer is forgotten, a repeat is answered as unknown and
// never reaches the plugin again. When every remembered command is still inside its deadline, a new one is refused
// rather than one of them forgotten. A malformed id is neither answered nor run.
func TestComputerCommandIsNeverRunTwice(t *testing.T) {
	e, work := startComputer(t, "full")
	e.node.dedup = safety.NewDedup(2, time.Minute)
	write := func(id, name string, deadlineMS int) {
		b, _ := json.Marshal(map[string]any{"op": "write", "path": filepath.Join(work, name), "content_b64": "eA=="})
		if err := e.conn.Command(protocol.Command{ID: id, Kind: protocol.KindFS, Value: b}, deadlineMS); err != nil {
			t.Fatal(err)
		}
	}
	reply := func(id string) protocol.Message {
		r, err := e.conn.Reply(id, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	list := func(id string, deadlineMS int) protocol.Message {
		b, _ := json.Marshal(map[string]any{"op": "list", "path": work})
		if err := e.conn.Command(protocol.Command{ID: id, Kind: protocol.KindFS, Value: b}, deadlineMS); err != nil {
			t.Fatal(err)
		}
		return reply(id)
	}
	flood := func(prefix string) { // commands without a deadline: nothing holds their answers
		for _, id := range []string{"a", "b", "c", "d"} {
			dataOf(t, list(prefix+id, 0))
		}
	}
	gone := func(name string) {
		if err := os.Remove(filepath.Join(work, name)); err != nil {
			t.Fatalf("the first %s did not run: %v", name, err)
		}
	}

	// Inside its deadline: the first answer again, nothing written a second time.
	write("held", "held", 20000)
	first := dataOf(t, reply("held"))
	gone("held")
	flood("f1-")
	write("held", "held", 20000)
	if again := dataOf(t, reply("held")); fmt.Sprint(again) != fmt.Sprint(first) {
		t.Fatalf("a repeat got a new answer: %v, first %v", again, first)
	}

	// No deadline, answer forgotten by the flood: unknown, not run again.
	write("loose", "loose", 0)
	dataOf(t, reply("loose"))
	gone("loose")
	flood("f2-")
	write("loose", "loose", 20000)
	nk := nackOf(t, reply("loose"))
	if nk.FaultCode != protocol.FaultExpired || !strings.Contains(nk.Message, "outcome is unknown") {
		t.Fatalf("a forgotten repeat: %+v", nk)
	}

	// Every remembered command still inside its deadline: a new id is refused, not run, and none is forgotten.
	dataOf(t, list("live", 20000))
	write("crowded", "crowded", 20000)
	if nk := nackOf(t, reply("crowded")); nk.FaultCode != protocol.FaultNotReady {
		t.Fatalf("a full cache: %+v", nk)
	}
	write("held", "held", 20000)
	if again := dataOf(t, reply("held")); fmt.Sprint(again) != fmt.Sprint(first) {
		t.Fatalf("a full cache forgot a live command: %v", again)
	}

	// A malformed id: no answer and nothing written.
	long := strings.Repeat("x", protocol.MaxCommandID+1)
	write(long, "bad", 20000)
	if r, err := e.conn.Reply(long, time.Second); err == nil {
		t.Fatalf("a malformed id was answered: %+v", r)
	}
	time.Sleep(200 * time.Millisecond)
	for _, name := range []string{"held", "loose", "crowded", "bad"} {
		if _, err := os.Stat(filepath.Join(work, name)); err == nil {
			t.Fatalf("%s was written again", name)
		}
	}
}

// A relayed computer action carries the requested level in its data (machine_use, requestedComputerLevel): the target
// checks it against its own and takes it out, so the plugin gets only the command's own fields and an exec (which
// refuses any field bot.command@1 does not name) still runs. Any other unknown field is still the plugin's to refuse.
func TestRelayedComputerExecReachesThePluginWithoutTheRelayLevel(t *testing.T) {
	e, _ := startComputer(t, "trusted")
	session := &machineRelay{ID: "rly_01J8Z4M2Q0R7T9YV3K6N8P1W2Z", Peer: "lnk_sender"}
	relayed := func(id, data string) relayReply {
		t.Helper()
		immediate, _, err := e.node.dispatchRelay(session, "computer", relayRequest{ID: id, Action: protocol.KindExec, Level: "trusted", Data: json.RawMessage(data)})
		if immediate || err != nil {
			t.Fatalf("%s: dispatched at once: %v", id, err)
		}
		f, err := e.conn.Expect(protocol.TypeRelayFrame, 15*time.Second, func(m protocol.Message) bool {
			var r relayReply
			return json.Unmarshal(m.(protocol.RelayFrame).Body, &r) == nil && r.ID == id
		})
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		var r relayReply
		_ = json.Unmarshal(f.Msg.(protocol.RelayFrame).Body, &r)
		return r
	}
	r := relayed("mrl_relayed_level", `{"argv":["python3","-c","print('relayed')"],"level":"trusted"}`)
	if !r.OK || !strings.Contains(string(r.Data), `relayed\n`) {
		t.Fatalf("relayed exec with its level: %+v %s", r, r.Data)
	}
	r = relayed("mrl_relayed_casing", `{"argv":["python3","-c","print('relayed')"],"Level":"trusted"}`)
	if !r.OK || !strings.Contains(string(r.Data), `relayed\n`) {
		t.Fatalf("relayed exec with its level written Level (Go reads it so): %+v %s", r, r.Data)
	}
	r = relayed("mrl_relayed_timeout", `{"argv":["python3","-c","print('relayed')"],"level":"trusted","timeout":5}`)
	if r.OK || !strings.Contains(r.Error, "timeout") {
		t.Fatalf("an unknown exec field through the relay: %+v", r)
	}
}
