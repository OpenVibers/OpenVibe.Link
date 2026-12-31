package main

// `openvibe-link tray`: the Link in its owner's notification area. It runs in the graphical session (not in the
// service), talks to the running Link over the local control socket like the other commands, and shows:
//
//   - the state in the icon: blue when all is well, amber while a computer request waits for an answer, red while a
//     stop is latched, grey when the Link does not answer;
//   - what waits for approval (the computer plugin at level "ask"), each with Approve and Deny (a copilot proposal:
//     Accept and Skip);
//   - Stop everything (the local kill switch), Resume, and the machines page on openvibe.bot.
//
// A new request also raises a desktop notification with Approve and Deny buttons where the desktop offers them
// (Linux, org.freedesktop.Notifications). While the tray runs, the computer plugin's own prompts stay quiet. The core
// refuses an Approve while the agent drives the mouse or keyboard and just after (agent.InputGuard), so an approved
// click cannot press Approve here; the tray then asks again.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/agent"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
)

// trayPoll is how often the tray asks the Link what changed.
const trayPoll = 1500 * time.Millisecond

// traySlots is how many waiting requests the menu lists (the plugin lets 8 wait at once).
const traySlots = 8

// Tray states, which pick the icon.
const (
	trayOK      = "ok"
	trayWaiting = "waiting"
	trayStopped = "stopped"
	trayDown    = "down"
)

// trayView is what the tray shows for one poll.
type trayView struct {
	State   string
	Tooltip string
	Header  string // the first, disabled menu line
	Level   string // the computer plugin's level, "" without it
	Stopped bool
	Online  bool
	Waiting []agent.Approval
	Panel   string // the machines page on the Bot this Link is paired with, "" if unknown
}

// viewOf builds the view from the Link's status and approvals; err is the socket error (the Link is not running).
func viewOf(st *agent.Status, list []agent.Approval, err error) trayView {
	if err != nil || st == nil {
		return trayView{State: trayDown, Tooltip: "OpenVibe Link: not running", Header: "The Link is not running · Voice: unavailable"}
	}
	v := trayView{Waiting: list, Panel: panelURL(st.Server)}
	if lv, ok := st.Telemetry.Sensors["computer_level"].(string); ok {
		v.Level = lv
	}
	v.Stopped = st.Latch.Local || st.Latch.Remote || st.Latch.Computer
	v.Online = st.Link.Connected
	link := "offline"
	if st.Link.Connected {
		link = "online"
	}
	switch {
	case v.Stopped:
		v.State = trayStopped
		v.Header = "Stopped: observe only"
	case len(list) > 0:
		v.State = trayWaiting
		v.Header = fmt.Sprintf("%d %s your answer", len(list), plural(len(list), "request waits for", "requests wait for"))
	default:
		v.State = trayOK
		v.Header = "OpenVibe Link: " + link
	}
	tip := []string{"OpenVibe Link: " + link}
	voice := "Voice: " + voiceText(st.Voice)
	v.Header += " · " + voice
	tip = append(tip, voice)
	if v.Level != "" {
		tip = append(tip, "computer level "+v.Level)
	}
	if v.Stopped {
		tip = append(tip, "stopped")
	}
	if len(list) > 0 {
		tip = append(tip, fmt.Sprintf("%d waiting", len(list)))
	}
	v.Tooltip = strings.Join(tip, ", ")
	return v
}

// Old daemons do not report voice. Absence does not mean it is off.
func voiceText(label string) string {
	if label == "" {
		return "unavailable"
	}
	return label
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// panelURL is the machines page of the Bot the Link is paired with: an https origin, or a loopback http one.
func panelURL(server string) string {
	u, err := url.Parse(strings.TrimSpace(server))
	if err != nil || u.Host == "" {
		return ""
	}
	host := u.Hostname()
	if u.Scheme != "https" && !(u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1")) {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/machines"
}

// The tray's menu shows a waiting request whole before its Approve: the summary in lines of trayLineRunes, at most
// trayDetailLines of them. A longer one offers no Approve there (only Deny and where to read it in full).
const (
	trayLineRunes   = 70
	trayDetailLines = 24
)

// trayNoticeMax is the longest summary a desktop notification shows with an Approve button; a desktop may cut a longer
// body, so a longer one is not approved from there.
const trayNoticeMax = 300

// trayFullView is where a request too long (or too private) for a surface is read in full and answered.
const trayFullView = "the tray's menu or with openvibe-link approvals"

// trayLineMark opens and closes each detail line in the menu, so a space where a line is cut stays visible (a menu
// may drop it at a line's edge) and the reader drops exactly the first and last character of each line.
const trayLineMark = "│"

// menuText is untrusted text as a menu item shows it literally on goos: a menu takes a lone mnemonic character as an
// access key and hides it (an underscore in a D-Bus menu on Linux, an ampersand on Windows), so a doubled one shows
// as itself. Without this, `a_b` reads `ab` and `cmd /c a&b` reads `cmd /c ab`.
func menuText(goos, s string) string {
	switch goos {
	case "linux":
		return strings.ReplaceAll(s, "_", "__")
	case "windows":
		return strings.ReplaceAll(s, "&", "&&")
	}
	return s
}

// slotLabel is one waiting request in the menu: its kind and what it would do, cut to fit a menu line. It only names
// the request; the whole text is in slotDetail, shown above the buttons.
func slotLabel(a agent.Approval) string {
	s := safety.DisplayText(a.Summary)
	if len([]rune(s)) > 70 {
		s = string([]rune(s)[:69]) + "…"
	}
	if a.Kind != "" {
		s = safety.DisplayText(a.Kind) + ": " + s
	}
	return menuText(runtime.GOOS, s)
}

// slotDetail is the whole summary as menu lines (cut only between lines, never shortened) and whether it fits the
// menu whole. When it does not, the only line says where to read it, and the slot offers no Approve. Each line is
// trayLineRunes of the summary between two trayLineMarks, its mnemonic characters doubled for this platform's menu:
// read back, it is the summary character for character, so two different requests never read the same.
func slotDetail(a agent.Approval) (lines []string, whole bool) {
	r := []rune(safety.DisplayText(a.Summary))
	if len(r) > trayLineRunes*trayDetailLines {
		return []string{"Too long to show whole here: read and answer it with openvibe-link approvals"}, false
	}
	for len(r) > 0 {
		n := min(len(r), trayLineRunes)
		lines = append(lines, trayLineMark+menuText(runtime.GOOS, string(r[:n]))+trayLineMark)
		r = r[n:]
	}
	return lines, true
}

// traySlot binds the rendered label, the whole text and both buttons to one immutable approval. Approvable is false
// when the menu cannot show the whole request: then only Deny is offered.
type traySlot struct {
	Label      string
	Detail     []string
	Approvable bool
	Approval   agent.Approval
	// Held: a stop is latched, so Approve is off (the Link refuses it too) and only Deny answers here.
	Held bool
	// Browser is "Answer in a browser" for a machine's request while stopped or offline: the machines page of the
	// Bot this Link is paired with, never an address the request carried. "" for none.
	Browser string
}

// same reports whether two slots draw the same menu (Detail is a slice, so the struct is not comparable).
func (s traySlot) same(o traySlot) bool {
	if s.Label != o.Label || s.Approvable != o.Approvable || s.Approval != o.Approval || s.Held != o.Held ||
		s.Browser != o.Browser || len(s.Detail) != len(o.Detail) {
		return false
	}
	for i := range s.Detail {
		if s.Detail[i] != o.Detail[i] {
			return false
		}
	}
	return true
}

// trayHeldNote heads a notification raised while a stop is latched.
const trayHeldNote = "Stopped: Approve waits until you resume. Deny still works."

// slotFor is one waiting request's menu line, its whole text and its buttons as the menu, the stop and the link allow
// them now (the phone's "Stop agents on this phone" and its "Answer in a browser" work the same way).
func slotFor(v trayView, a agent.Approval) traySlot {
	detail, whole := slotDetail(a)
	s := traySlot{Label: slotLabel(a), Detail: detail, Approvable: whole, Approval: a, Held: v.Stopped}
	if a.Plugin == "machine-access" && (v.Stopped || !v.Online) && v.Panel != "" {
		s.Browser = v.Panel
	}
	return s
}

// trayNotice is a desktop notification for a waiting request: Approvable only when its body shows the request whole
// (and the request is not private: a shell line's detail never goes into a notification) and no stop holds it. Browser
// is the slot's "Answer in a browser" address, "" for none.
type trayNotice struct {
	Title, Body string
	Approvable  bool
	Yes, No     string
	Browser     string
}

// noticeOf builds the notification for a request as its slot allows it now; actions says whether the desktop shows
// buttons. again marks a second asking after a refused answer, or the stop that holds it.
func noticeOf(s traySlot, again string, actions bool) trayNotice {
	a := s.Approval
	n := trayNotice{Title: "OpenVibe: your agent asks", Yes: "Approve", No: "Deny", Approvable: true, Browser: s.Browser}
	if a.Plugin == "machine-access" {
		n.Yes = "Allow"
	}
	if a.Copilot {
		n.Title, n.Yes, n.No = "OpenVibe: your agent proposes a step", "Accept", "Skip"
	}
	if a.Plugin == "machine-access" {
		n.Title = a.Title
		if n.Title == "" {
			n.Title = "Machine asks for access"
		}
	}
	body := safety.DisplayText(a.Summary)
	switch {
	case a.Private:
		body = "Your agent asks to run a shell line. Its detail stays in the approval view: read it in full in " + trayFullView + ", and answer it there."
		n.Approvable = false
	case len([]rune(body)) > trayNoticeMax:
		body = "This request is too long to show whole here. Read it in full in " + trayFullView + ", and answer it there."
		n.Approvable = false
	}
	if s.Held {
		// The Link refuses it too: no surface offers an Approve the stop holds.
		n.Approvable = false
	}
	if again != "" {
		body = again + "\n" + body
	}
	if !actions {
		if n.Approvable {
			body += "\nopenvibe-link approve " + safety.QuoteHint(a.ID) + "  (or deny " + safety.QuoteHint(a.ID) + ")"
		} else {
			body += "\nopenvibe-link deny " + safety.QuoteHint(a.ID) + " refuses it"
		}
	}
	if a.Copilot && a.Editable && n.Approvable {
		body += "\nOther text: openvibe-link edit " + safety.QuoteHint(a.ID) + " '<your text>'"
	}
	n.Body = body
	return n
}

// trayUI is the notification-area side (systray on Linux and Windows; a fake in tests).
type trayUI interface {
	SetIcon(state string)
	SetTooltip(string)
	SetHeader(string)
	SetLevel(string)
	SetStopped(bool)
	SetSlots([]traySlot) // one label per waiting request, at most traySlots; the rest hidden
	SetPanel(bool)
}

// notifier raises and takes down desktop notifications (D-Bus on Linux, a dialog on macOS; nothing on Windows).
type notifier interface {
	// Ask shows a request with the buttons its slot allows now (no Approve while a stop holds it); again marks a
	// second asking after a refused answer, or the stop.
	Ask(s traySlot, again string)
	Close(id string)
	Info(title, body string)
	// Answers carries {id, approved} when a notification's button is pressed; nil if there are none.
	Answers() <-chan trayAnswer
	Shut()
}

type trayAnswer struct {
	ID       string
	Approved bool
}

type nopNotifier struct{}

func (nopNotifier) Ask(traySlot, string)       {}
func (nopNotifier) Close(string)               {}
func (nopNotifier) Info(string, string)        {}
func (nopNotifier) Answers() <-chan trayAnswer { return nil }
func (nopNotifier) Shut()                      {}

// trayCore polls the Link and drives the UI and the notifications; the platform files only wire it up.
type trayCore struct {
	sock   string
	ui     trayUI
	note   notifier
	pollMu sync.Mutex // serialize concurrent UI refreshes
	mu     sync.Mutex
	view   trayView
	shown  map[string]string // approval id with a notification up → what it offered (noticeKey)
	// claim: tell the Link a tray shows every request, so the computer plugin's own prompts stay quiet. The macOS
	// dialogs do not claim it: they ask for a machine's requests only, and the plugin keeps asking for its own.
	claim bool
}

func newTrayCore(sock string, ui trayUI, note notifier) *trayCore {
	if note == nil {
		note = nopNotifier{}
	}
	return &trayCore{sock: sock, ui: ui, note: note, shown: map[string]string{}, claim: true}
}

// noticeKey is what a request's notification offers beyond its text: a different one asks again.
func noticeKey(s traySlot) string {
	return fmt.Sprintf("held=%t browser=%s", s.Held, s.Browser)
}

func (t *trayCore) call(req localctl.Request) (localctl.Response, error) {
	return localctl.Call(t.sock, req, 2*time.Second)
}

// tick asks the Link for its status and approvals, says the tray is there, and updates everything.
func (t *trayCore) tick() trayView {
	t.pollMu.Lock()
	defer t.pollMu.Unlock()
	var st *agent.Status
	var list []agent.Approval
	resp, err := t.call(localctl.Request{Cmd: localctl.CmdStatus})
	if err == nil {
		var s agent.Status
		if err = json.Unmarshal(resp.Data, &s); err == nil {
			st = &s
		}
	}
	if err == nil {
		if resp, aerr := t.call(localctl.Request{Cmd: localctl.CmdApprovals}); aerr == nil {
			_ = json.Unmarshal(resp.Data, &list)
		}
		if t.claim {
			_, _ = t.call(localctl.Request{Cmd: localctl.CmdTray, On: true})
		}
	}
	v := viewOf(st, list, err)
	t.mu.Lock()
	t.view = v
	fresh, gone := []traySlot{}, []string{}
	now := map[string]bool{}
	for _, a := range list {
		now[a.ID] = true
		// A stop latched or cleared, or the hand-over coming or going, asks again: a notification raised before the
		// stop never keeps its Approve, and one raised while stopped gets it back at Resume.
		s := slotFor(v, a)
		if key := noticeKey(s); t.shown[a.ID] != key {
			fresh = append(fresh, s)
			t.shown[a.ID] = key
		}
	}
	for id := range t.shown {
		if !now[id] {
			gone = append(gone, id)
			delete(t.shown, id)
		}
	}
	t.mu.Unlock()
	for _, id := range gone {
		t.note.Close(id)
	}
	for _, s := range fresh {
		if s.Held {
			t.note.Ask(s, trayHeldNote)
		} else {
			t.note.Ask(s, "")
		}
	}
	slots := make([]traySlot, 0, traySlots)
	for i, a := range v.Waiting {
		if i == traySlots {
			break
		}
		slots = append(slots, slotFor(v, a))
	}
	t.ui.SetIcon(v.State)
	t.ui.SetTooltip(v.Tooltip)
	t.ui.SetHeader(v.Header)
	t.ui.SetLevel(v.Level)
	t.ui.SetStopped(v.Stopped)
	t.ui.SetSlots(slots)
	t.ui.SetPanel(v.Panel != "")
	return v
}

// answer approves or denies one request; a refusal (the agent just used the mouse or keyboard) asks again.
func (t *trayCore) answer(a agent.Approval, approved bool) error {
	cmd := localctl.CmdDeny
	if approved {
		cmd = localctl.CmdApprove
	}
	_, err := t.call(localctl.Request{Cmd: cmd, ID: a.ID})
	if err != nil {
		if approved && strings.Contains(err.Error(), "mouse or keyboard") {
			t.mu.Lock()
			s := slotFor(t.view, a)
			t.mu.Unlock()
			t.note.Ask(s, "Not taken: the agent was using the mouse or keyboard. Answer again if it was you.")
		} else {
			t.note.Info("OpenVibe Link", err.Error())
		}
		return err
	}
	t.mu.Lock()
	delete(t.shown, a.ID)
	t.mu.Unlock()
	t.note.Close(a.ID)
	return nil
}

// answerByID is a notification's button: the request must still wait.
func (t *trayCore) answerByID(id string, approved bool) error {
	t.mu.Lock()
	var found *agent.Approval
	for i := range t.view.Waiting {
		if t.view.Waiting[i].ID == id {
			a := t.view.Waiting[i]
			found = &a
			break
		}
	}
	t.mu.Unlock()
	if found == nil {
		return errors.New("it no longer waits")
	}
	return t.answer(*found, approved)
}

func (t *trayCore) stop() error {
	_, err := t.call(localctl.Request{Cmd: localctl.CmdStop})
	return err
}

func (t *trayCore) resume() error {
	_, err := t.call(localctl.Request{Cmd: localctl.CmdResume})
	return err
}

// quit tells the Link the tray is gone (the plugin prompts again) and takes the notifications down.
func (t *trayCore) quit() {
	if t.claim {
		_, _ = t.call(localctl.Request{Cmd: localctl.CmdTray, On: false})
	}
	t.mu.Lock()
	ids := make([]string, 0, len(t.shown))
	for id := range t.shown {
		ids = append(ids, id)
	}
	t.shown = map[string]string{}
	t.mu.Unlock()
	for _, id := range ids {
		t.note.Close(id)
	}
	t.note.Shut()
}

func (t *trayCore) panel() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.view.Panel
}

// cmdTray runs the tray, or with --autostart on|off adds it to (or removes it from) the session's start.
func cmdTray(g *globals, autostart string, stdout io.Writer) error {
	switch autostart {
	case "":
		return runTray(g)
	case "on", "off":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		return trayAutostart(autostart == "on", exe, g.home, stdout)
	}
	return fmt.Errorf("--autostart is on or off")
}

// trayDesktopEntry is the XDG autostart entry that starts the tray when its owner signs in (Linux).
func trayDesktopEntry(exe, home string) string {
	line := shellQuote(exe) + " tray"
	if home != "" {
		line += " --home " + shellQuote(home)
	}
	return "[Desktop Entry]\nType=Application\nName=OpenVibe Link\nComment=Approve what your agents ask to do on this computer\n" +
		"Exec=" + line + "\nIcon=dialog-question\nTerminal=false\nX-GNOME-Autostart-enabled=true\nNoDisplay=false\n"
}

// shellQuote quotes one Exec argument the way the desktop entry spec reads them.
func shellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\"'\\$`") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", `$`, `\$`)
	return `"` + r.Replace(s) + `"`
}

// trayAutostartPath is where the Linux autostart entry goes: $XDG_CONFIG_HOME/autostart, else ~/.config/autostart.
func trayAutostartPath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "autostart", "openvibe-link-tray.desktop"), nil
}

// ---- icons ---------------------------------------------------------------------------------------------------------

var trayColors = map[string]color.NRGBA{
	trayOK:      {0x3b, 0x82, 0xf6, 0xff}, // the OpenVibe blue
	trayWaiting: {0xf5, 0x9e, 0x0b, 0xff},
	trayStopped: {0xdc, 0x26, 0x26, 0xff},
	trayDown:    {0x9c, 0xa3, 0xaf, 0xff},
}

// trayImage draws the tray icon: a filled disc in the state's colour with a white ring-and-dot (the Link's mark);
// while something waits the dot becomes a bar, an exclamation.
func trayImage(state string, size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	c, ok := trayColors[state]
	if !ok {
		c = trayColors[trayDown]
	}
	white := color.NRGBA{0xff, 0xff, 0xff, 0xff}
	r := float64(size) / 2
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx, dy := float64(x)+0.5-r, float64(y)+0.5-r
			d := math.Hypot(dx, dy)
			a := clamp01(r - d) // anti-aliased edge of the disc
			if a <= 0 {
				continue
			}
			px := c
			ring := math.Abs(d - r*0.55)
			if state == trayWaiting {
				// an exclamation mark: a bar and a dot
				if (math.Abs(dx) < r*0.13 && dy > -r*0.55 && dy < r*0.15) || math.Hypot(dx, dy-r*0.42) < r*0.14 {
					px = white
				}
			} else if ring < r*0.1 || d < r*0.18 {
				px = white
			}
			px.A = uint8(float64(px.A) * a)
			img.SetNRGBA(x, y, px)
		}
	}
	return img
}

func clamp01(v float64) float64 { return math.Max(0, math.Min(1, v)) }

// trayPNG is the icon for the StatusNotifierItem (Linux), which takes PNG bytes.
func trayPNG(state string) []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, trayImage(state, 64))
	return b.Bytes()
}

// trayICO is the icon for Windows: a 32×32 32-bit ICO (BMP image with its AND mask), which LoadImage reads.
func trayICO(state string) []byte {
	const size = 32
	img := trayImage(state, size)
	var dib bytes.Buffer
	hdr := struct {
		Size                         uint32
		Width, Height                int32
		Planes, BitCount             uint16
		Compression, SizeImage       uint32
		XPels, YPels, Used, Imported int32
	}{40, size, size * 2, 1, 32, 0, size * size * 4, 0, 0, 0, 0}
	_ = binary.Write(&dib, binary.LittleEndian, hdr)
	for y := size - 1; y >= 0; y-- { // bottom-up rows, BGRA
		for x := 0; x < size; x++ {
			p := img.NRGBAAt(x, y)
			dib.Write([]byte{p.B, p.G, p.R, p.A})
		}
	}
	dib.Write(make([]byte, size*4)) // the AND mask: 32 bits a row, all zero (alpha decides)
	var out bytes.Buffer
	_ = binary.Write(&out, binary.LittleEndian, [3]uint16{0, 1, 1}) // ICONDIR: reserved, type icon, one image
	entry := struct {
		W, H, Colors, Reserved uint8
		Planes, BitCount       uint16
		Bytes, Offset          uint32
	}{size, size, 0, 0, 1, 32, uint32(dib.Len()), 6 + 16}
	_ = binary.Write(&out, binary.LittleEndian, entry)
	out.Write(dib.Bytes())
	return out.Bytes()
}

// forwardTrayClicks captures the nonce when the button is created, not at click
// handling time. Removing the menu closes its channel and ends this goroutine.
func forwardTrayClicks(clicks <-chan struct{}, answers chan<- trayAnswer, nonce string, approved bool) {
	go func() {
		for range clicks {
			select {
			case answers <- trayAnswer{ID: nonce, Approved: approved}:
			default:
			}
		}
	}()
}

// forwardTrayOpens is forwardTrayClicks for "Answer in a browser": the address is the one drawn with the item.
func forwardTrayOpens(clicks <-chan struct{}, opens chan<- string, u string) {
	go func() {
		for range clicks {
			select {
			case opens <- u:
			default:
			}
		}
	}()
}
