package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/agent"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
)

func TestTrayViewStates(t *testing.T) {
	if v := viewOf(nil, nil, errors.New("dial unix: no such file")); v.State != trayDown || !strings.Contains(v.Tooltip, "not running") {
		t.Fatalf("no Link: %+v", v)
	}
	st := &agent.Status{Server: "https://openvibe.bot", Link: agent.LinkStatus{Connected: true}}
	st.Telemetry.Sensors = map[string]any{"computer_level": "ask"}
	v := viewOf(st, nil, nil)
	if v.State != trayOK || v.Level != "ask" || v.Panel != "https://openvibe.bot/machines" || v.Tooltip != "OpenVibe Link: online, Voice: unavailable, computer level ask" {
		t.Fatalf("all well: %+v", v)
	}
	v = viewOf(st, []agent.Approval{{ID: "a"}, {ID: "b"}}, nil)
	if v.State != trayWaiting || v.Header != "2 requests wait for your answer · Voice: unavailable" || !strings.HasSuffix(v.Tooltip, "2 waiting") {
		t.Fatalf("waiting: %+v", v)
	}
	if v = viewOf(st, []agent.Approval{{ID: "a"}}, nil); v.Header != "1 request waits for your answer · Voice: unavailable" {
		t.Fatalf("one waiting: %q", v.Header)
	}
	st.Latch = safety.LatchState{Local: true}
	if v = viewOf(st, []agent.Approval{{ID: "a"}}, nil); v.State != trayStopped || !v.Stopped {
		t.Fatalf("a latched stop wins over waiting: %+v", v)
	}
}

func TestTrayPanelURLOnlyForTheBot(t *testing.T) {
	for in, want := range map[string]string{
		"https://openvibe.bot":         "https://openvibe.bot/machines",
		"https://openvibe.bot/api/x":   "https://openvibe.bot/machines",
		"http://127.0.0.1:4100":        "http://127.0.0.1:4100/machines",
		"http://example.com":           "",
		"javascript:alert(1)":          "",
		"":                             "",
		"file:///etc/passwd":           "",
		"https://user@openvibe.bot:44": "https://openvibe.bot:44/machines", // no user info
	} {
		if got := panelURL(in); got != want {
			t.Errorf("panelURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTraySlotLabel(t *testing.T) {
	if got := slotLabel(agent.Approval{Kind: "exec", Summary: "run  echo\nhi"}); got != `exec: run  echo\u000ahi` {
		t.Fatalf("label: %q", got)
	}
	long := slotLabel(agent.Approval{Kind: "input", Summary: strings.Repeat("é", 100)})
	if !strings.HasSuffix(long, "…") || len([]rune(long)) != len("input: ")+70 {
		t.Fatalf("long label: %q (%d runes)", long, len([]rune(long)))
	}
}

// The menu never approves from the cut label: the whole summary is in the slot, above its buttons, and a request too
// long to show whole there offers only Deny.
func TestTraySlotShowsTheWholeRequestBeforeApprove(t *testing.T) {
	long := "run shell line (PowerShell): " + strings.Repeat("Remove-Item C:\\keep\\x; ", 30) + "TAIL-SENTINEL"
	lines, whole := slotDetail(agent.Approval{Kind: "exec", Summary: long})
	if !whole || menuReadBack(t, runtime.GOOS, lines) != safety.DisplayText(long) || !strings.Contains(lines[len(lines)-1], "TAIL-SENTINEL") {
		t.Fatalf("the slot must carry the whole summary: whole=%v %q", whole, lines)
	}
	for _, l := range lines {
		if n := len([]rune(menuShown(runtime.GOOS, l))); n > trayLineRunes+2 {
			t.Fatalf("a menu line of %d runes", n)
		}
	}
	huge := strings.Repeat("x", trayLineRunes*trayDetailLines+1)
	if lines, whole := slotDetail(agent.Approval{Summary: huge}); whole || len(lines) != 1 || strings.Contains(lines[0], "xxx") {
		t.Fatalf("too long for the menu: whole=%v %q", whole, lines)
	}
}

// menuShown is a menu item's label as a menu shows it on goos: a lone mnemonic character (an underscore in a D-Bus menu,
// an ampersand on Windows) is hidden and a doubled one shows once; a menu may also drop spaces at the label's edges.
func menuShown(goos, label string) string {
	mark := map[string]rune{"linux": '_', "windows": '&'}[goos]
	var b strings.Builder
	r := []rune(label)
	for i := 0; i < len(r); i++ {
		if mark != 0 && r[i] == mark {
			if i+1 < len(r) && r[i+1] == mark {
				b.WriteRune(mark)
				i++
			}
			continue
		}
		b.WriteRune(r[i])
	}
	return strings.TrimSpace(b.String())
}

// menuReadBack is what the owner reads from a slot's detail lines: each line as the menu shows it, without the
// first and last character (the line marks), the lines joined.
func menuReadBack(t *testing.T, goos string, lines []string) string {
	t.Helper()
	var b strings.Builder
	for _, l := range lines {
		r := []rune(menuShown(goos, l))
		if len(r) < 2 || string(r[0]) != trayLineMark || string(r[len(r)-1]) != trayLineMark {
			t.Fatalf("a detail line without its marks as the menu shows it: %q", string(r))
		}
		b.WriteString(string(r[1 : len(r)-1]))
	}
	return b.String()
}

// The tray's menu is a private approval view: what the owner reads there before Approve is the request character for
// character, so two different (harmless) requests never read the same, on Linux's D-Bus menu, on Windows and
// elsewhere. Neither a mnemonic character nor a space where a line is cut may vanish.
func TestTrayMenuShowsDistinctSafeDummyScopesDistinctly(t *testing.T) {
	x70 := strings.Repeat("x", trayLineRunes)
	pairs := [][2]string{
		{"run shell line (sh): sh -c 'echo a_b'", "run shell line (sh): sh -c 'echo ab'"},
		{"run shell line (cmd): cmd /c 'echo a&b'", "run shell line (cmd): cmd /c 'echo ab'"},
		{"run shell line (cmd): cmd /c 'echo a&&b'", "run shell line (cmd): cmd /c 'echo a&b'"},
		{x70 + " rm-dummy", x70 + "rm-dummy"},               // a space opening a line
		{x70[:69] + " echo-dummy", x70[:69] + "echo-dummy"}, // a space closing a line
	}
	// Every platform's menu shows menuText's output as the text itself.
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, p := range pairs {
			for _, summary := range p {
				if got := menuShown(goos, menuText(goos, summary)); got != summary {
					t.Fatalf("a menu on %s shows %q for %q", goos, got, summary)
				}
			}
		}
	}
	// What this platform's menu shows of a slot: the whole request, read back exactly, never two requests alike.
	goos := runtime.GOOS
	for _, p := range pairs {
		var read [2]string
		for i, summary := range p {
			lines, whole := slotDetail(agent.Approval{Kind: "exec", Summary: summary})
			if !whole {
				t.Fatalf("%q fits the menu", summary)
			}
			read[i] = menuReadBack(t, goos, lines)
			if read[i] != safety.DisplayText(summary) {
				t.Fatalf("the menu (%s) reads %q for %q", goos, read[i], summary)
			}
		}
		if read[0] == read[1] {
			t.Fatalf("two different requests read the same in the menu (%s): %q", goos, read[0])
		}
	}
	if label := menuShown(goos, slotLabel(agent.Approval{Kind: "exec", Summary: "run a_b & c"})); label != "exec: run a_b & c" {
		t.Fatalf("the slot's label on %s reads %q", goos, label)
	}
}

// A desktop notification shows a request whole with Approve, or without Approve and without its detail; a private
// request (a shell line, a decoded command) never puts its detail in a notification.
func TestTrayNoticeNeverApprovesCutOrPrivateText(t *testing.T) {
	const secret = "DECODED-SENTINEL-7f3a"
	short := noticeOf(traySlot{Approval: agent.Approval{ID: "c1", Kind: "exec", Summary: "run echo hi"}}, "", true)
	if !short.Approvable || short.Body != "run echo hi" || short.Yes != "Approve" {
		t.Fatalf("a short request: %+v", short)
	}
	private := agent.Approval{ID: "c2", Kind: "exec", Private: true, Summary: "run shell line (PowerShell): " + secret}
	for _, actions := range []bool{true, false} {
		n := noticeOf(traySlot{Approval: private}, "", actions)
		if n.Approvable || strings.Contains(n.Body, secret) || !strings.Contains(n.Body, "openvibe-link approvals") {
			t.Fatalf("a private request (actions %v): %+v", actions, n)
		}
		if !actions && strings.Contains(n.Body, "openvibe-link approve '") {
			t.Fatalf("a private request's hint offers approve: %q", n.Body)
		}
	}
	if again := noticeOf(traySlot{Approval: private}, "Not taken", true); again.Approvable || strings.Contains(again.Body, secret) {
		t.Fatalf("asking again: %+v", again)
	}
	long := noticeOf(traySlot{Approval: agent.Approval{ID: "c3", Kind: "exec", Summary: strings.Repeat("y", trayNoticeMax) + secret}}, "", true)
	if long.Approvable || strings.Contains(long.Body, secret) {
		t.Fatalf("a request too long for a notification: %+v", long)
	}
}

func TestTrayIcons(t *testing.T) {
	for _, state := range []string{trayOK, trayWaiting, trayStopped, trayDown} {
		img, err := png.Decode(bytes.NewReader(trayPNG(state)))
		if err != nil || img.Bounds().Dx() != 64 {
			t.Fatalf("%s png: %v %v", state, err, img.Bounds())
		}
		_, _, _, a := img.At(0, 0).RGBA()
		if a != 0 {
			t.Fatalf("%s: the corner is transparent", state)
		}
		ico := trayICO(state)
		if !bytes.Equal(ico[:6], []byte{0, 0, 1, 0, 1, 0}) || ico[6] != 32 || ico[7] != 32 {
			t.Fatalf("%s ico header: % x", state, ico[:8])
		}
		if size := binary.LittleEndian.Uint32(ico[14:18]); int(size) != len(ico)-22 || size != 40+32*32*4+32*4 {
			t.Fatalf("%s ico image size %d of %d", state, size, len(ico))
		}
		if binary.LittleEndian.Uint32(ico[22:26]) != 40 {
			t.Fatalf("%s: BITMAPINFOHEADER", state)
		}
	}
	ok, _ := png.Decode(bytes.NewReader(trayPNG(trayOK)))
	waiting, _ := png.Decode(bytes.NewReader(trayPNG(trayWaiting)))
	r1, g1, b1, _ := ok.At(10, 32).RGBA()
	r2, g2, b2, _ := waiting.At(10, 32).RGBA()
	if r1 == r2 && g1 == g2 && b1 == b2 {
		t.Fatal("waiting and all-well icons look the same")
	}
}

func TestTrayDesktopEntry(t *testing.T) {
	e := trayDesktopEntry("/opt/Open Vibe/openvibe-link", "/home/a/node home")
	if !strings.Contains(e, `Exec="/opt/Open Vibe/openvibe-link" tray --home "/home/a/node home"`+"\n") || !strings.HasPrefix(e, "[Desktop Entry]\n") {
		t.Fatalf("entry:\n%s", e)
	}
	if e := trayDesktopEntry("/usr/local/bin/openvibe-link", ""); !strings.Contains(e, "Exec=/usr/local/bin/openvibe-link tray\n") {
		t.Fatalf("entry:\n%s", e)
	}
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if p, err := trayAutostartPath(); err != nil || p != filepath.Join(dir, "autostart", "openvibe-link-tray.desktop") {
		t.Fatalf("path %q %v", p, err)
	}
}

// fakeNode answers the control socket like a running Link with the computer plugin at level ask.
type fakeNode struct {
	mu       sync.Mutex
	list     []agent.Approval
	refuse   int // approvals to refuse as "the agent is using the mouse or keyboard"
	answered []string
	tray     []bool
	stopped  bool
	offline  bool
}

func (f *fakeNode) handle(r localctl.Request) localctl.Response {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Cmd {
	case localctl.CmdStatus:
		st := agent.Status{Server: "https://openvibe.bot", Link: agent.LinkStatus{Connected: !f.offline}, Latch: safety.LatchState{Local: f.stopped}}
		st.Telemetry.Sensors = map[string]any{"computer_level": "ask"}
		b, _ := json.Marshal(st)
		return localctl.Response{OK: true, Data: b}
	case localctl.CmdApprovals:
		b, _ := json.Marshal(f.list)
		return localctl.Response{OK: true, Data: b}
	case localctl.CmdTray:
		f.tray = append(f.tray, r.On)
		return localctl.Response{OK: true}
	case localctl.CmdApprove, localctl.CmdDeny:
		if r.Cmd == localctl.CmdApprove && f.refuse > 0 {
			f.refuse--
			return localctl.Response{Error: "the agent is using the mouse or keyboard (or just did): answer again in a moment"}
		}
		for i, a := range f.list {
			if a.ID == r.ID {
				f.list = append(f.list[:i], f.list[i+1:]...)
				f.answered = append(f.answered, r.Cmd+" "+r.ID)
				return localctl.Response{OK: true}
			}
		}
		return localctl.Response{Error: "nothing with the id waits"}
	case localctl.CmdStop:
		f.stopped = true
		return localctl.Response{OK: true}
	case localctl.CmdResume:
		f.stopped = false
		return localctl.Response{OK: true}
	}
	return localctl.Response{Error: "unknown"}
}

type fakeUI struct {
	state, tooltip, header, level string
	stopped, panel                bool
	slots                         []string
	bindings                      []traySlot
}

func (u *fakeUI) SetIcon(s string)    { u.state = s }
func (u *fakeUI) SetTooltip(s string) { u.tooltip = s }
func (u *fakeUI) SetHeader(s string)  { u.header = s }
func (u *fakeUI) SetLevel(s string)   { u.level = s }
func (u *fakeUI) SetStopped(b bool)   { u.stopped = b }
func (u *fakeUI) SetSlots(l []traySlot) {
	u.bindings = l
	u.slots = nil
	for _, s := range l {
		u.slots = append(u.slots, s.Label)
	}
}
func (u *fakeUI) SetPanel(b bool)               { u.panel = b }
func (n *fakeNotes) Answers() <-chan trayAnswer { return nil }
func (n *fakeNotes) Shut()                      { n.shut = true }

type fakeNotes struct {
	asked  []string // id, or "id again" for a second asking
	closed []string
	infos  []string
	shut   bool
}

func (n *fakeNotes) Ask(s traySlot, again string) {
	a := s.Approval
	if again != "" {
		n.asked = append(n.asked, a.ID+" again")
		return
	}
	n.asked = append(n.asked, a.ID)
}
func (n *fakeNotes) Close(id string)     { n.closed = append(n.closed, id) }
func (n *fakeNotes) Info(_, body string) { n.infos = append(n.infos, body) }

func TestTrayCoreAgainstANode(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovt") // short: unix socket paths are limited to ~100 bytes
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "n.sock")
	f := &fakeNode{list: []agent.Approval{{ID: "c1", Kind: "exec", Summary: "run echo hi", ExpiresS: 120}}, refuse: 1}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = localctl.Serve(ctx, sock, f.handle) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	ui, notes := &fakeUI{}, &fakeNotes{}
	core := newTrayCore(sock, ui, notes)

	core.tick()
	if ui.state != trayWaiting || ui.level != "ask" || !ui.panel || len(ui.slots) != 1 || ui.slots[0] != "exec: run echo hi" {
		t.Fatalf("ui after the first poll: %+v", ui)
	}
	if b := ui.bindings[0]; !b.Approvable || menuReadBack(t, runtime.GOOS, b.Detail) != "run echo hi" {
		t.Fatalf("the slot shows the whole request before Approve: %+v", b)
	}
	if strings.Join(notes.asked, ",") != "c1" || len(f.tray) != 1 || !f.tray[0] {
		t.Fatalf("asked %v, tray %v", notes.asked, f.tray)
	}
	core.tick()
	if len(notes.asked) != 1 {
		t.Fatalf("asked again without a change: %v", notes.asked)
	}

	a := ui.bindings[0].Approval
	if a.ID != "c1" {
		t.Fatalf("slot 0: %+v", a)
	}
	if err := core.answer(a, true); err == nil {
		t.Fatal("the Link refused the approval; the tray should say so")
	}
	if strings.Join(notes.asked, ",") != "c1,c1 again" {
		t.Fatalf("a refused approval asks again: %v", notes.asked)
	}
	if err := core.answerByID("c1", true); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.answered, ",") != "approve c1" || strings.Join(notes.closed, ",") != "c1" {
		t.Fatalf("answered %v closed %v", f.answered, notes.closed)
	}
	core.tick()
	if ui.state != trayOK || len(ui.slots) != 0 || len(notes.closed) != 1 {
		t.Fatalf("after the answer: ui %+v closed %v", ui, notes.closed)
	}

	// A request answered elsewhere (the CLI, or it expired) takes its notification down at the next poll.
	f.mu.Lock()
	f.list = append(f.list, agent.Approval{ID: "c2", Kind: "input", Summary: "click at 1, 2"})
	f.mu.Unlock()
	core.tick()
	f.mu.Lock()
	f.list = nil
	f.mu.Unlock()
	core.tick()
	if strings.Join(notes.asked, ",") != "c1,c1 again,c2" || strings.Join(notes.closed, ",") != "c1,c2" {
		t.Fatalf("asked %v closed %v", notes.asked, notes.closed)
	}
	if err := core.answerByID("c2", false); err == nil {
		t.Fatal("answered a request that no longer waits")
	}

	if err := core.stop(); err != nil {
		t.Fatal(err)
	}
	core.tick()
	if ui.state != trayStopped || !ui.stopped {
		t.Fatalf("stopped: %+v", ui)
	}
	if err := core.resume(); err != nil {
		t.Fatal(err)
	}
	core.tick()
	if ui.state != trayOK || ui.stopped {
		t.Fatalf("resumed: %+v", ui)
	}

	core.quit()
	if last := f.tray[len(f.tray)-1]; last || !notes.shut {
		t.Fatalf("quit tells the Link and shuts the notifier: tray %v shut %v", f.tray, notes.shut)
	}
	cancel()
	time.Sleep(50 * time.Millisecond)
	core.tick()
	if ui.state != trayDown {
		t.Fatalf("the Link gone: %+v", ui)
	}
}

func TestTrayClickRetainsRenderedNonce(t *testing.T) {
	clicks := make(chan struct{}, 1)
	answers := make(chan trayAnswer, 1)
	forwardTrayClicks(clicks, answers, "old-nonce", true)
	core := newTrayCore("", &fakeUI{}, nil)
	core.view = trayView{Waiting: []agent.Approval{{ID: "replacement-nonce"}}}
	// A click queued while the old label was on screen is delivered after reorder.
	clicks <- struct{}{}
	close(clicks)
	select {
	case a := <-answers:
		if a.ID != "old-nonce" {
			t.Fatal("click rebound", a)
		}
		if err := core.answerByID(a.ID, a.Approved); err == nil {
			t.Fatal("stale click accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("click lost")
	}
}

// TestTrayStopHoldsApproveAndHandsOver: a latched stop turns every Approve off (only Deny answers) and a new request's
// notification says so; a machine's request gets "Answer in a browser" while stopped or offline, always the paired
// Bot's machines page; after Resume and online, Approve is back and there is no hand-over.
func TestTrayStopHoldsApproveAndHandsOver(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovt")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "n.sock")
	f := &fakeNode{stopped: true, list: []agent.Approval{
		{ID: "c1", Kind: "exec", Summary: "run echo hi"},
		{ID: "m1", Plugin: "machine-access", Kind: "Machine access", Summary: "Send you files, for 1 hour"},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = localctl.Serve(ctx, sock, f.handle) }()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
	}
	ui, notes := &fakeUI{}, &fakeNotes{}
	core := newTrayCore(sock, ui, notes)
	slots := func() map[string]traySlot {
		core.tick()
		out := map[string]traySlot{}
		for _, s := range ui.bindings {
			out[s.Approval.ID] = s
		}
		return out
	}
	const page = "https://openvibe.bot/machines"
	got := slots()
	if !got["c1"].Held || !got["m1"].Held || got["c1"].Browser != "" || got["m1"].Browser != page {
		t.Fatalf("stopped: %+v", got)
	}
	if strings.Join(notes.asked, ",") != "c1 again,m1 again" {
		t.Fatalf("a request raised while stopped says so: %v", notes.asked)
	}
	f.mu.Lock()
	f.stopped = false
	f.mu.Unlock()
	if got = slots(); got["c1"].Held || got["m1"].Held || got["m1"].Browser != "" {
		t.Fatalf("resumed and online: %+v", got)
	}
	f.mu.Lock()
	f.offline = true
	f.mu.Unlock()
	if got = slots(); got["m1"].Held || got["m1"].Browser != page || got["c1"].Browser != "" {
		t.Fatalf("offline: %+v", got)
	}
	opens := make(chan string, 1)
	clicks := make(chan struct{}, 1)
	forwardTrayOpens(clicks, opens, got["m1"].Browser)
	clicks <- struct{}{}
	close(clicks)
	if u := <-opens; u != page {
		t.Fatalf("Answer in a browser opened %q", u)
	}
}

func TestStatusAndTrayShowLocalVoiceWithoutAControl(t *testing.T) {
	for _, label := range []string{"set to listen for “hey desk”", "paused by stop", "off", "not ready", "unavailable"} {
		t.Run(label, func(t *testing.T) {
			st := agent.Status{Voice: label}
			v := viewOf(&st, nil, nil)
			if !strings.Contains(v.Header, "Voice: "+label) || !strings.Contains(v.Tooltip, "Voice: "+label) {
				t.Fatalf("tray header %q, tooltip %q", v.Header, v.Tooltip)
			}
			var out bytes.Buffer
			writeRunningStatus(&out, st, "fixture")
			if !strings.Contains(out.String(), "Voice:    "+label+"\n") {
				t.Fatalf("status: %q", out.String())
			}
		})
	}
}

// TestTraySlotRedrawsWhenTheStopOrTheTextChanges: the menu keeps a drawn slot only while everything it draws is the
// same; a stop latched or cleared (Held), the hand-over appearing (Browser), or a different whole text redraws it, so a
// greyed-out Approve never stays live or stale.
func TestTraySlotRedrawsWhenTheStopOrTheTextChanges(t *testing.T) {
	a := agent.Approval{ID: "m1", Plugin: "machine-access", Summary: "Send you files, for 1 hour"}
	run := slotFor(trayView{Online: true, Panel: "https://openvibe.bot/machines"}, a)
	if !run.same(slotFor(trayView{Online: true, Panel: "https://openvibe.bot/machines"}, a)) {
		t.Fatal("an unchanged slot redraws")
	}
	held := slotFor(trayView{Stopped: true, Online: true, Panel: "https://openvibe.bot/machines"}, a)
	if run.same(held) || held.same(run) {
		t.Fatalf("a latched stop keeps the live Approve: %+v", held)
	}
	offline := slotFor(trayView{Panel: "https://openvibe.bot/machines"}, a)
	if run.same(offline) || offline.Held || offline.Browser == "" {
		t.Fatalf("going offline keeps the slot without its hand-over: %+v", offline)
	}
	b := a
	b.Summary = strings.Repeat("y", trayLineRunes) + "z"
	c := a
	c.Summary = strings.Repeat("y", trayLineRunes) + "w"
	if slotFor(trayView{Online: true}, b).same(slotFor(trayView{Online: true}, c)) {
		t.Fatal("a different whole text keeps the old menu")
	}
	long := a
	long.Summary = strings.Repeat("x", trayLineRunes*trayDetailLines+1)
	if s := slotFor(trayView{Stopped: true}, long); s.Approvable || !s.Held {
		t.Fatalf("a request too long for the menu offers Approve, or a stop does not hold it: %+v", s)
	}
	// A computer request never gets the hand-over, so only Held tells its live Approve from the greyed-out one.
	exec := agent.Approval{ID: "c1", Kind: "exec", Summary: "run echo hi"}
	page := trayView{Online: true, Panel: "https://openvibe.bot/machines"}
	stopped := page
	stopped.Stopped = true
	if live, off := slotFor(page, exec), slotFor(stopped, exec); live.same(off) || off.same(live) {
		t.Fatalf("a latched stop keeps a computer request's live Approve: %+v", off)
	}
	// The next request in the same place with the same words has another nonce: the old Approve must not answer it.
	next := exec
	next.ID = "c2"
	if slotFor(page, exec).same(slotFor(page, next)) {
		t.Fatal("a new request with the same words keeps the old request's buttons")
	}
}

// TestTrayHoldsApproveForEveryStop: the owner's remote stop and the computer's own stop hold Approve in the tray just as
// the local stop does, with the hand-over for a machine's request; with no stop, nothing is held.
func TestTrayHoldsApproveForEveryStop(t *testing.T) {
	list := []agent.Approval{{ID: "c1", Kind: "exec", Summary: "run echo hi"},
		{ID: "m1", Plugin: "machine-access", Kind: "Machine access", Summary: "Send you files, for 1 hour"}}
	for name, latch := range map[string]safety.LatchState{"local": {Local: true}, "remote": {Remote: true, RemoteReason: "owner"},
		"computer": {Computer: true}, "none": {}} {
		st := &agent.Status{Server: "https://openvibe.bot", Link: agent.LinkStatus{Connected: true}, Latch: latch}
		v := viewOf(st, list, nil)
		c, m := slotFor(v, list[0]), slotFor(v, list[1])
		want := name != "none"
		if c.Held != want || m.Held != want || c.Browser != "" || (m.Browser != "") != want {
			t.Fatalf("%s stop: computer %+v, machine %+v", name, c, m)
		}
	}
}
