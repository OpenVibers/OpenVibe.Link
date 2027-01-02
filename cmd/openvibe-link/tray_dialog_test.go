package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/agent"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
)

// fakeOsa stands in for osascript: each dialog waits until the test presses one of its buttons, even after it was
// taken down (osascript may print an answer while it is being stopped).
type fakeOsa struct {
	mu      sync.Mutex
	dialogs []*fakeDialog
	opened  []string
}

type fakeDialog struct {
	script string
	ctx    context.Context
	press  chan string
}

func (f *fakeOsa) run(ctx context.Context, script string) (string, bool) {
	if strings.HasPrefix(script, "display notification") {
		return "", true
	}
	d := &fakeDialog{script: script, ctx: ctx, press: make(chan string, 1)}
	f.mu.Lock()
	f.dialogs = append(f.dialogs, d)
	f.mu.Unlock()
	return <-d.press, true
}

func (f *fakeOsa) open(u string) {
	f.mu.Lock()
	f.opened = append(f.opened, u)
	f.mu.Unlock()
}

// shown waits for the n-th dialog (1-based) and returns it.
func (f *fakeOsa) shown(t *testing.T, n int) *fakeDialog {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		f.mu.Lock()
		if len(f.dialogs) >= n {
			d := f.dialogs[n-1]
			f.mu.Unlock()
			return d
		}
		f.mu.Unlock()
	}
	t.Fatalf("dialog %d never showed", n)
	return nil
}

func (f *fakeOsa) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.dialogs)
}

func (f *fakeOsa) release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.dialogs {
		select {
		case d.press <- "":
		default:
		}
	}
}

func pressed(d *fakeDialog, button string) {
	d.press <- "button returned:" + button + ", gave up:false"
}

// noAnswer: nothing reaches the tray from the dialogs within a moment.
func noAnswer(t *testing.T, d *dialogNotifier, why string) {
	t.Helper()
	select {
	case a := <-d.Answers():
		t.Fatalf("%s: answered %+v", why, a)
	case <-time.After(300 * time.Millisecond):
	}
}

func oneAnswer(t *testing.T, d *dialogNotifier) trayAnswer {
	t.Helper()
	select {
	case a := <-d.Answers():
		return a
	case <-time.After(3 * time.Second):
		t.Fatal("the dialog's answer never came")
	}
	return trayAnswer{}
}

// TestMacDialogHoldsAllowAndHandsOver: on macOS a machine's access request is asked with a dialog under the tray's
// rules. While a stop is latched it has no Allow (a forged "Allow" answers nothing) and offers "Answer in a browser",
// which opens the paired Bot's machines page; Resume asks again with Allow; a stop latched while the Allow dialog is up
// takes it down and a late press on it answers nothing. The computer plugin keeps its own dialogs (no tray claim).
func TestMacDialogHoldsAllowAndHandsOver(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovt")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "n.sock")
	f := &fakeNode{stopped: true, list: []agent.Approval{
		{ID: "c1", Kind: "exec", Summary: "run echo hi"},
		{ID: "m1", Plugin: "machine-access", Kind: "Machine access", Title: `Ada's "laptop" asks`, Summary: "Send you files, for 1 hour"},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = localctl.Serve(ctx, sock, f.handle) }()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
	}
	osa := &fakeOsa{}
	defer osa.release()
	dialogs := newDialogNotifier(osa.run, osa.open)
	core := newTrayCore(sock, noMenuUI{}, dialogs)
	core.claim = false
	const page = "https://openvibe.bot/machines"
	set := func(stopped bool) {
		f.mu.Lock()
		f.stopped = stopped
		f.mu.Unlock()
	}

	core.tick()
	held := osa.shown(t, 1)
	if !strings.Contains(held.script, `buttons {"Deny", "Answer in a browser"} default button "Deny"`) ||
		strings.Contains(held.script, `"Allow"`) || !strings.Contains(held.script, trayHeldNote) ||
		!strings.Contains(held.script, `with title "Ada's \"laptop\" asks"`) {
		t.Fatalf("held dialog: %s", held.script)
	}
	if strings.Contains(held.script, "run echo hi") {
		t.Fatal("the computer plugin's request belongs to its own dialog")
	}
	if len(f.tray) != 0 {
		t.Fatalf("the macOS dialogs claimed the tray, silencing the plugin's prompts: %v", f.tray)
	}
	pressed(held, "Allow") // not a button on this dialog
	noAnswer(t, dialogs, "a held dialog")
	core.tick()
	if osa.count() != 1 {
		t.Fatal("asked again without a change")
	}

	// The hand-over on a fresh held dialog opens the page bound when it was drawn, and answers nothing.
	dialogs.Ask(slotFor(core.view, f.list[1]), trayHeldNote)
	pressed(osa.shown(t, 2), trayBrowserButton)
	noAnswer(t, dialogs, "Answer in a browser")
	osa.mu.Lock()
	opened := strings.Join(osa.opened, ",")
	osa.mu.Unlock()
	if opened != page {
		t.Fatalf("Answer in a browser opened %q", opened)
	}

	set(false)
	core.tick()
	live := osa.shown(t, 3)
	if !strings.Contains(live.script, `buttons {"Deny", "Allow"} default button "Deny"`) || strings.Contains(live.script, trayHeldNote) {
		t.Fatalf("after Resume: %s", live.script)
	}

	// Changed while it waited: the stop latches while Allow is on the screen.
	set(true)
	core.tick()
	again := osa.shown(t, 4)
	if live.ctx.Err() == nil {
		t.Fatal("the Allow dialog stayed up under the stop")
	}
	if strings.Contains(again.script, `"Allow"`) {
		t.Fatalf("asked again under the stop: %s", again.script)
	}
	pressed(live, "Allow") // late: its dialog was replaced
	noAnswer(t, dialogs, "a late Allow on a dialog the stop replaced")

	pressed(again, "Deny")
	if a := oneAnswer(t, dialogs); a.ID != "m1" || a.Approved {
		t.Fatalf("Deny: %+v", a)
	}
	set(false)
	core.tick()
	pressed(osa.shown(t, 5), "Allow")
	a := oneAnswer(t, dialogs)
	if a.ID != "m1" || !a.Approved {
		t.Fatalf("Allow: %+v", a)
	}
	if err := core.answerByID(a.ID, a.Approved); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.answered, ",") != "approve m1" {
		t.Fatalf("answered %v", f.answered)
	}
	core.quit()
	if len(f.tray) != 0 {
		t.Fatalf("quit told the Link a tray left: %v", f.tray)
	}
}

// TestTrayNotificationAsksAgainWhenTheStopChanges: a desktop notification raised before a stop is raised again with
// no Approve once the stop latches, and again with Approve after Resume (Linux's notifications use the same notice).
func TestTrayNotificationAsksAgainWhenTheStopChanges(t *testing.T) {
	a := agent.Approval{ID: "c1", Kind: "exec", Summary: "run echo hi"}
	run := trayView{Online: true, Panel: "https://openvibe.bot/machines"}
	stopped := run
	stopped.Stopped = true
	if n := noticeOf(slotFor(stopped, a), trayHeldNote, true); n.Approvable {
		t.Fatalf("a held notification offers Approve: %+v", n)
	}
	if n := noticeOf(slotFor(stopped, a), trayHeldNote, false); strings.Contains(n.Body, "openvibe-link approve ") {
		t.Fatalf("a held notification's hint offers approve: %q", n.Body)
	}
	if n := noticeOf(slotFor(run, a), "", true); !n.Approvable {
		t.Fatalf("a live notification lost its Approve: %+v", n)
	}

	dir, err := os.MkdirTemp("", "ovt")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "n.sock")
	f := &fakeNode{list: []agent.Approval{a}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = localctl.Serve(ctx, sock, f.handle) }()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
	}
	notes := &fakeNotes{}
	core := newTrayCore(sock, &fakeUI{}, notes)
	core.tick()
	f.mu.Lock()
	f.stopped = true
	f.mu.Unlock()
	core.tick()
	core.tick()
	f.mu.Lock()
	f.stopped = false
	f.mu.Unlock()
	core.tick()
	if got := strings.Join(notes.asked, ","); got != "c1,c1 again,c1" {
		t.Fatalf("asked %s", got)
	}
}

type noMenuUI struct{}

func (noMenuUI) SetIcon(string)      {}
func (noMenuUI) SetTooltip(string)   {}
func (noMenuUI) SetHeader(string)    {}
func (noMenuUI) SetLevel(string)     {}
func (noMenuUI) SetStopped(bool)     {}
func (noMenuUI) SetSlots([]traySlot) {}
func (noMenuUI) SetPanel(bool)       {}
