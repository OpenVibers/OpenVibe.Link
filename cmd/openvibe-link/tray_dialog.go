package main

import (
	"context"
	"strings"
	"sync"

	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
)

// The macOS approval dialog for a machine's access request (`openvibe-link tray` on macOS, which has no menu): the
// same rules as the tray's slot. Deny is the default button; Allow is left off while a stop is latched (the Link
// refuses it too); "Answer in a browser" is there while stopped or offline and opens the machines page bound when the
// dialog was drawn. The computer plugin keeps its own dialog for its requests (a stop denies those).

// trayBrowserButton is the hand-over's label, the same words as the tray's menu item.
const trayBrowserButton = "Answer in a browser"

// dialogNotifier shows one dialog per waiting machine request. run shows one AppleScript and returns what it printed
// (false: it never asked or was taken down); open opens an address in the browser. Both are osascript and open(1) on
// macOS, fakes in tests.
type dialogNotifier struct {
	run     func(ctx context.Context, script string) (string, bool)
	open    func(string)
	mu      sync.Mutex
	up      map[string]*dialogUp // approval id → the dialog shown for it now
	answers chan trayAnswer
	shut    bool
}

// dialogUp is one shown dialog; only the one still in up for its id may answer.
type dialogUp struct{ cancel context.CancelFunc }

func newDialogNotifier(run func(context.Context, string) (string, bool), open func(string)) *dialogNotifier {
	return &dialogNotifier{run: run, open: open, up: map[string]*dialogUp{}, answers: make(chan trayAnswer, 8)}
}

// dialogButtons are the dialog's buttons, left to right: Deny, the hand-over when there is one, Allow when the slot
// may approve now.
func dialogButtons(n trayNotice) []string {
	b := []string{n.No}
	if n.Browser != "" {
		b = append(b, trayBrowserButton)
	}
	if n.Approvable {
		b = append(b, n.Yes)
	}
	return b
}

// dialogScript is the AppleScript that asks: untrusted words quoted, Deny the default, giving up with the request.
func dialogScript(n trayNotice, expiresS int64) string {
	q := make([]string, 0, 3)
	for _, b := range dialogButtons(n) {
		q = append(q, osaQuote(b))
	}
	script := "display dialog " + osaQuote(n.Body) + " with title " + osaQuote(safety.DisplayText(n.Title)) +
		" buttons {" + strings.Join(q, ", ") + "} default button " + osaQuote(n.No)
	if expiresS > 0 {
		script += " giving up after " + itoa(expiresS)
	}
	return script + " with icon caution"
}

// dialogPressed is the button osascript reports ("button returned:Deny, gave up:false"), "" when it gave up.
func dialogPressed(out string) string {
	out = strings.TrimSpace(out)
	if strings.Contains(out, "gave up:true") {
		return ""
	}
	b, ok := strings.CutPrefix(out, "button returned:")
	if !ok {
		return ""
	}
	b, _, _ = strings.Cut(b, ", gave up:")
	return b
}

func (d *dialogNotifier) Ask(s traySlot, again string) {
	if s.Approval.Plugin != "machine-access" {
		return
	}
	n := noticeOf(s, again, true)
	script := dialogScript(n, s.Approval.ExpiresS)
	ctx, cancel := context.WithCancel(context.Background())
	me := &dialogUp{cancel: cancel}
	id := s.Approval.ID
	d.mu.Lock()
	if d.shut {
		d.mu.Unlock()
		cancel()
		return
	}
	old := d.up[id]
	d.up[id] = me
	d.mu.Unlock()
	if old != nil {
		old.cancel()
	}
	go func() {
		out, ok := d.run(ctx, script)
		d.mu.Lock()
		current := d.up[id] == me
		if current {
			delete(d.up, id)
		}
		d.mu.Unlock()
		cancel()
		// A dialog replaced (the stop latched or cleared) or taken down answers nothing, whatever was pressed on it.
		if !current || !ok {
			return
		}
		var a *trayAnswer
		switch pressed := dialogPressed(out); {
		case pressed == n.No:
			a = &trayAnswer{ID: id}
		case pressed == n.Yes && n.Approvable:
			a = &trayAnswer{ID: id, Approved: true}
		case pressed == trayBrowserButton && n.Browser != "":
			d.open(n.Browser)
		}
		if a != nil {
			select {
			case d.answers <- *a:
			default:
			}
		}
	}()
}

func (d *dialogNotifier) Close(id string) {
	d.mu.Lock()
	old := d.up[id]
	delete(d.up, id)
	d.mu.Unlock()
	if old != nil {
		old.cancel()
	}
}

func (d *dialogNotifier) Info(title, body string) {
	script := "display notification " + osaQuote(body) + " with title " + osaQuote(title)
	go d.run(context.Background(), script)
}

func (d *dialogNotifier) Answers() <-chan trayAnswer { return d.answers }

func (d *dialogNotifier) Shut() {
	d.mu.Lock()
	d.shut = true
	up := d.up
	d.up = map[string]*dialogUp{}
	d.mu.Unlock()
	for _, u := range up {
		u.cancel()
	}
}
