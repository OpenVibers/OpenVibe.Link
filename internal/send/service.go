package send

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/lockeropen"
)

// maxClipboardText is what one clipboard item may carry. A copied paragraph is tiny; a whole document is not what
// clipboard sync is for.
const maxClipboardText = 64 << 10

// maxClipboardEnvelope bounds the base64 Locker envelope a clipboard item can have, with room for the header and
// padding. While auto-accept is off, the service only opens items below it, so a large file is never marked accepted
// just to learn that it is not clipboard text.
const maxClipboardEnvelope = 160 << 10

// clipboardHoldLease is how long a manual clipboard transfer pauses automatic sync unless the window renews it. A window
// that is closed in the middle of one never leaves sync paused for longer than this.
const clipboardHoldLease = 30 * time.Second

// clipboardHoldLimit bounds one hold however often it is renewed. The window's Accept makes two relay calls, each of
// which may take the client's 45 s, so a slow relay outlasts one lease; a window whose transfer hangs still never pauses
// sync for longer than this.
const clipboardHoldLimit = 2 * time.Minute

// maxClipboardHolds bounds how many manual transfers can pause sync at once.
const maxClipboardHolds = 8

// ErrTooManyHolds is returned when too many manual clipboard transfers already run.
var ErrTooManyHolds = errors.New("too many clipboard transfers are running; wait for one to finish")

// Relay is the part of *Client the service uses, so the service can be tested without a network.
type Relay interface {
	Targets(ctx context.Context) ([]Machine, error)
	Inbox(ctx context.Context) ([]Item, error)
	Accept(ctx context.Context, id string) (string, error)
	Complete(ctx context.Context, id string) error
	Send(ctx context.Context, target, envelope string) error
}

// Direct is this machine's queue of items another of the owner's machines handed over on the local network. The
// service only opens items whose sender is one of this account's machines; a granted transfer from another account
// stays in the window for the person to answer.
type Direct interface {
	Items() []Incoming
	Accept(id string) (string, error)
	Complete(id string) error
}

type ServiceOptions struct {
	Relay      Relay
	Direct     Direct
	Key        JWK
	Principal  string
	Downloads  string
	Clipboard  Clipboard
	Settings   func() Settings
	Log        *slog.Logger
	OnActivity func(string)
	Now        func() time.Time
}

// Service is Link Send's background half: it receives items for this machine when the person turned auto-accept on,
// keeps the clipboard in step with their other machines when clipboard sync is on, and otherwise leaves everything
// in the window for a person to answer. It never sends in clear and never opens an item before deciding to keep it.
type Service struct {
	opt ServiceOptions

	mu         sync.Mutex
	handled    map[string]bool
	inspected  map[string]Settings
	failed     map[string]bool
	clipPrimed bool
	clipLast   string
	clipKnown  string
	// holds are the manual clipboard transfers running in the window, by id.
	holds map[string]clipboardHold
	// writeSeq counts the clipboard writes Link announced (the daemon's own and each window Accept's), and
	// daemonWriting the daemon's that are still between their count and their check. A change count moved by any write,
	// so a write that overlapped another one cannot tell whose change it saw, and is never a yes.
	writeSeq      uint64
	daemonWriting int
}

// clipboardHold is one manual transfer's pause: until is when its lease ends, limit when it ends however it is renewed.
type clipboardHold struct {
	until, limit time.Time
	// marked says the window is about to write clipboard text in this hold; before and countErr are the change count
	// read just then (countErr set when the clipboard keeps none or it could not be read).
	marked   bool
	before   uint64
	countErr error
	// seq is writeSeq when the write was announced; shared says another write was already on its way then, and open
	// that this one has not been checked yet (so a write announced meanwhile overlaps it).
	seq    uint64
	shared bool
	open   bool
}

// ErrHoldEnded is returned when a clipboard hold already ended, so a late check cannot finish anything.
var ErrHoldEnded = errors.New("this clipboard transfer already ended")

// errNotMarked is returned when the window checks a write it never announced.
var errNotMarked = errors.New("the clipboard was not read before this write")

// ErrClipboardUnchecked is returned when Link has no way to look at this clipboard (no change count, and the text cannot
// be read back, as on a Linux desktop without wl-clipboard, xclip or xsel). It is not a yes: the window saves the text
// as a file instead, rather than asking the person to try again forever.
// The window's panel knows it by its Unchecked method, so it needs no import of this package.
var ErrClipboardUnchecked error = uncheckedError{}

type uncheckedError struct{}

func (uncheckedError) Error() string {
	return "Link cannot read this computer's clipboard to check the write"
}
func (uncheckedError) Unchecked() bool { return true }

func NewService(opt ServiceOptions) *Service {
	if opt.Log == nil {
		opt.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Clipboard == nil {
		opt.Clipboard = SystemClipboard()
	}
	return &Service{opt: opt, handled: map[string]bool{}, inspected: map[string]Settings{}, failed: map[string]bool{}, holds: map[string]clipboardHold{}}
}

// Run polls the relay and the direct queue, and reads this machine's clipboard while the person has that switch on,
// until ctx ends. Registration and the direct listener belong to the window (internal/agent), not here.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	s.poll(ctx)
	s.syncClipboard(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.poll(ctx)
			s.syncClipboard(ctx)
		}
	}
}

func (s *Service) settings() Settings {
	if s.opt.Settings == nil {
		return DefaultSettings()
	}
	return s.opt.Settings()
}

func (s *Service) activity(text string) {
	if s.opt.OnActivity != nil && strings.TrimSpace(text) != "" {
		s.opt.OnActivity(text)
	}
}

type waiting struct {
	id        string
	sender    string
	bytes     int64
	transport string
}

func (s *Service) poll(ctx context.Context) {
	settings := s.settings()
	if !settings.AutoAccept && !settings.Clipboard {
		return
	}
	if !settings.AutoAccept && s.clipboardHeld() {
		// Only clipboard items could be handled now, and the window is moving clipboard text by hand.
		return
	}
	var items []waiting
	if s.opt.Relay != nil {
		relayItems, err := s.opt.Relay.Inbox(ctx)
		if err != nil {
			s.opt.Log.Debug("Link Send inbox could not be read", "err", err)
		}
		for _, item := range relayItems {
			items = append(items, waiting{id: item.ID, sender: item.SenderName, bytes: item.Bytes, transport: "relay"})
		}
	}
	var direct []Incoming
	if s.opt.Direct != nil {
		direct = s.opt.Direct.Items()
	}
	if len(direct) > 0 {
		own, err := s.ownMachines(ctx)
		if err != nil {
			s.opt.Log.Debug("Link Send could not check its own machines", "err", err)
			direct = nil
		}
		for _, item := range direct {
			if !own[item.Sender] {
				continue
			}
			items = append(items, waiting{id: item.ID, sender: item.SenderName, bytes: item.Bytes, transport: "direct"})
		}
	}
	for _, item := range items {
		if !s.shouldLook(settings, item.bytes) {
			continue
		}
		s.mu.Lock()
		done := s.handled[item.id] || s.failed[item.id]
		before, seen := s.inspected[item.id]
		s.mu.Unlock()
		if done || (seen && before == settings) {
			continue
		}
		s.handle(ctx, settings, item)
	}
}

// shouldLook says whether an item could be one this machine handles with the switches as they are. When auto-accept
// is off only a clipboard-sized item is opened, because only its kind can make it something to keep now.
func (s *Service) shouldLook(settings Settings, bytes int64) bool {
	if settings.AutoAccept {
		return true
	}
	return settings.Clipboard && bytes > 0 && bytes <= maxClipboardEnvelope
}

func (s *Service) ownMachines(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	if s.opt.Relay == nil {
		return out, nil
	}
	machines, err := s.opt.Relay.Targets(ctx)
	if err != nil {
		return nil, err
	}
	for _, machine := range machines {
		out[machine.ID] = true
	}
	return out, nil
}

func (s *Service) handle(ctx context.Context, settings Settings, item waiting) {
	envelope, err := s.envelope(ctx, item)
	if err != nil {
		s.opt.Log.Debug("a waiting item could not be fetched", "id", item.id, "err", err)
		return
	}
	raw, err := lockeropen.DecodeEnvelope(envelope)
	if err != nil {
		s.fail(item, "A transfer could not be opened; ask the other machine to send it again.")
		return
	}
	plain, err := lockeropen.Open(raw, lockeropen.JWK{Kty: s.opt.Key.Kty, Crv: s.opt.Key.Crv, X: s.opt.Key.X, Y: s.opt.Key.Y, D: s.opt.Key.D},
		lockeropen.Subject{Type: "link", ID: s.opt.Principal})
	if err != nil {
		s.fail(item, "A transfer was not encrypted for this machine, so Link could not open it.")
		return
	}
	packed, err := Unpack(plain)
	if err != nil {
		s.fail(item, "A transfer did not arrive in full; ask the other machine to send it again.")
		return
	}
	switch packed.Kind {
	case KindClipboard:
		if !settings.Clipboard {
			s.inspect(item, settings)
			return
		}
		if s.opt.Clipboard == nil {
			s.inspect(item, settings)
			return
		}
		if len(packed.Data) > maxClipboardText {
			s.fail(item, "Copied text from another machine was too large to put on this clipboard.")
			return
		}
		seq, shared, ok := s.beginDaemonWrite()
		if !ok {
			// Left unmarked: the next poll after the manual transfer puts it on the clipboard.
			return
		}
		defer s.endDaemonWrite()
		text := string(packed.Data)
		before, countErr := ReadChangeCount(ctx, s.opt.Clipboard)
		if s.clipboardHeld() {
			// The window took a hold while the count was read: it is putting its own text there now.
			return
		}
		if err := s.opt.Clipboard.Write(ctx, text); err != nil {
			s.opt.Log.Warn("copied text could not be put on the clipboard", "err", err)
			s.inspect(item, settings)
			return
		}
		// Remembered as received even when the write cannot be confirmed below: if it landed after all, the next sync
		// must not send it back out as a copy made here.
		s.mu.Lock()
		s.clipKnown = text
		s.mu.Unlock()
		if !s.landed(ctx, text, before, countErr) || s.writeShared(seq, shared) {
			// A window Accept that wrote at the same time may have made the change seen here. Either way the sender keeps waiting and the item stays in the window, rather than being reported as delivered.
			s.opt.Log.Warn("copied text did not reach the clipboard", "id", item.id)
			s.inspect(item, settings)
			return
		}
		s.mu.Lock()
		s.clipKnown, s.clipLast = text, text
		s.mu.Unlock()
		s.complete(ctx, item)
		s.activity("Put copied text from " + orMachine(item.sender) + " on this computer's clipboard")
	default:
		if !settings.AutoAccept {
			s.inspect(item, settings)
			return
		}
		path, err := Save(s.opt.Downloads, packed.Name, packed.Data)
		if err != nil {
			s.fail(item, err.Error())
			return
		}
		s.complete(ctx, item)
		s.activity("Saved " + baseName(path) + " from " + orMachine(item.sender) + " to Downloads")
	}
}

func (s *Service) envelope(ctx context.Context, item waiting) (string, error) {
	if item.transport == "direct" {
		if s.opt.Direct == nil {
			return "", errors.New("the direct queue is not available")
		}
		return s.opt.Direct.Accept(item.id)
	}
	if s.opt.Relay == nil {
		return "", errors.New("this machine is not paired for Link Send")
	}
	return s.opt.Relay.Accept(ctx, item.id)
}

func (s *Service) complete(ctx context.Context, item waiting) {
	var err error
	if item.transport == "direct" {
		err = s.opt.Direct.Complete(item.id)
	} else {
		err = s.opt.Relay.Complete(ctx, item.id)
	}
	if err != nil {
		// The item is already saved here; a lost completion only leaves the sender waiting until the relay expires it.
		s.opt.Log.Warn("the relay did not learn an item was saved", "id", item.id, "err", err)
	}
	s.mu.Lock()
	s.handled[item.id] = true
	delete(s.inspected, item.id)
	s.mu.Unlock()
}

// inspect remembers that this item was opened under these switches and left for the person. It is looked at again
// only after a switch changes, so a file that is waiting does not get accepted on every poll.
func (s *Service) inspect(item waiting, settings Settings) {
	s.mu.Lock()
	s.inspected[item.id] = settings
	s.mu.Unlock()
}

func (s *Service) fail(item waiting, text string) {
	s.mu.Lock()
	s.failed[item.id] = true
	s.mu.Unlock()
	s.opt.Log.Warn("a Link Send item could not be received", "id", item.id)
	s.activity(text)
}

// landed says whether a write reached the clipboard: its change count advanced past the one read before the write.
// A clipboard without a change count (X11 and Wayland tools) has to read the text back instead.
func (s *Service) landed(ctx context.Context, text string, before uint64, countErr error) bool {
	landed, _ := s.check(ctx, text, before, countErr)
	return landed
}

// check is landed, and also says whether Link could look at all: false when the clipboard keeps no count and its text
// cannot be read back.
func (s *Service) check(ctx context.Context, text string, before uint64, countErr error) (landed, checked bool) {
	if countErr == nil {
		after, err := ReadChangeCount(ctx, s.opt.Clipboard)
		// A count that wrapped around still differs, so "advanced" is any change.
		return err == nil && after != before, true
	}
	got, err := s.opt.Clipboard.Read(ctx)
	if err != nil {
		return false, false
	}
	return got == text, true
}

// beginDaemonWrite announces the daemon's own clipboard write, unless a hold is running (ok false then).
func (s *Service) beginDaemonWrite() (seq uint64, shared, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneHoldsLocked()
	if len(s.holds) > 0 {
		return 0, false, false
	}
	s.writeSeq++
	shared = s.openWritesLocked("") > 0
	s.daemonWriting++
	return s.writeSeq, shared, true
}

func (s *Service) endDaemonWrite() {
	s.mu.Lock()
	s.daemonWriting--
	s.mu.Unlock()
}

// writeShared says whether another write was on its way when this one was announced, or was announced since.
func (s *Service) writeShared(seq uint64, shared bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return shared || s.writeSeq != seq
}

// openWritesLocked counts the announced writes not checked yet, but for the one in hold except.
func (s *Service) openWritesLocked(except string) int {
	n := s.daemonWriting
	for id, hold := range s.holds {
		if id != except && hold.open {
			n++
		}
	}
	return n
}

// HoldClipboard pauses automatic clipboard sync while the window moves clipboard text by hand, so the daemon neither
// sends the same text a second time nor writes over what the window is putting there. It returns the hold's id; the
// pause ends at ReleaseClipboard or when its lease runs out, whichever comes first (see RenewClipboard).
func (s *Service) HoldClipboard() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := "clh_" + hex.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneHoldsLocked()
	if len(s.holds) >= maxClipboardHolds {
		return "", ErrTooManyHolds
	}
	now := s.opt.Now()
	s.holds[id] = clipboardHold{until: now.Add(clipboardHoldLease), limit: now.Add(clipboardHoldLimit)}
	return id, nil
}

// RenewClipboard extends one running hold by another lease, so a transfer that waits on a slow relay stays paused while
// the window still works on it, but never past clipboardHoldLimit. A hold that already ended is not started again: it
// returns false.
func (s *Service) RenewClipboard(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneHoldsLocked()
	hold, ok := s.holds[id]
	if !ok {
		return false
	}
	hold.until = s.opt.Now().Add(clipboardHoldLease)
	if hold.until.After(hold.limit) {
		hold.until = hold.limit
	}
	s.holds[id] = hold
	return true
}

// MarkClipboard is called by the window inside its hold, just before it writes received text to the clipboard itself:
// it reads the change count then, so ClipboardLanded can tell whether that write reached the clipboard.
func (s *Service) MarkClipboard(ctx context.Context, id string) error {
	s.mu.Lock()
	s.pruneHoldsLocked()
	hold, ok := s.holds[id]
	if !ok {
		s.mu.Unlock()
		return ErrHoldEnded
	}
	// Announced before the count is read, so a write that starts while it is read overlaps this one.
	s.writeSeq++
	hold.marked, hold.seq, hold.shared, hold.open = false, s.writeSeq, s.openWritesLocked(id) > 0, true
	s.holds[id] = hold
	s.mu.Unlock()
	before, countErr := ReadChangeCount(ctx, s.opt.Clipboard)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneHoldsLocked()
	hold, ok = s.holds[id]
	if !ok {
		return ErrHoldEnded
	}
	hold.marked, hold.before, hold.countErr = true, before, countErr
	s.holds[id] = hold
	return nil
}

// ClipboardLanded says whether the window's own write of text reached the clipboard, by the same rule the daemon uses
// for its own writes (landed). It is fenced by the hold: once the hold ended, the daemon may have written the clipboard
// itself, so a check that ends after that is ErrHoldEnded and never a yes.
func (s *Service) ClipboardLanded(ctx context.Context, id, text string) (bool, error) {
	s.mu.Lock()
	s.pruneHoldsLocked()
	hold, ok := s.holds[id]
	s.mu.Unlock()
	if !ok {
		return false, ErrHoldEnded
	}
	if !hold.marked {
		return false, errNotMarked
	}
	if s.opt.Clipboard == nil {
		return false, nil
	}
	landed, checked := s.check(ctx, text, hold.before, hold.countErr)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneHoldsLocked()
	current, ok := s.holds[id]
	if !ok {
		return false, ErrHoldEnded
	}
	current.open = false
	s.holds[id] = current
	if hold.shared || s.writeSeq != hold.seq {
		// Another write was on its way while this one was: the change seen may be that one's.
		return false, nil
	}
	if !checked {
		return false, ErrClipboardUnchecked
	}
	if landed {
		// Received text, not a copy made here: the sync after the hold must not send it back out.
		s.clipKnown, s.clipLast = text, text
	}
	return landed, nil
}

// ReleaseClipboard ends one hold. It is fenced by id: a late release of a hold that already ran out, or of another
// window's hold, changes nothing and returns false.
func (s *Service) ReleaseClipboard(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneHoldsLocked()
	if _, ok := s.holds[id]; !ok {
		return false
	}
	delete(s.holds, id)
	s.resumeLocked()
	return true
}

func (s *Service) clipboardHeld() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneHoldsLocked()
	return len(s.holds) > 0
}

func (s *Service) pruneHoldsLocked() {
	if len(s.holds) == 0 {
		return
	}
	now := s.opt.Now()
	for id, hold := range s.holds {
		if !now.Before(hold.until) {
			delete(s.holds, id)
		}
	}
	s.resumeLocked()
}

// resumeLocked starts sync again from what is on the clipboard now: the text a manual transfer put there or sent is
// only remembered, never sent again.
func (s *Service) resumeLocked() {
	if len(s.holds) == 0 {
		s.clipPrimed = false
	}
}

// syncClipboard sends copied text to the person's other machines while the switch is on. Text only, and the first
// thing it sees after the switch is turned on is only remembered, never sent.
func (s *Service) syncClipboard(ctx context.Context) {
	settings := s.settings()
	if !settings.Clipboard || s.opt.Clipboard == nil || s.opt.Relay == nil {
		s.mu.Lock()
		s.clipPrimed = false
		s.mu.Unlock()
		return
	}
	if s.clipboardHeld() {
		return
	}
	text, err := s.opt.Clipboard.Read(ctx)
	if err != nil {
		return
	}
	s.mu.Lock()
	if !s.clipPrimed {
		s.clipPrimed, s.clipLast = true, text
		s.mu.Unlock()
		return
	}
	changed := text != s.clipLast
	echo := text == s.clipKnown
	if changed && !echo {
		s.clipKnown = ""
	}
	s.clipLast = text
	s.mu.Unlock()
	if !changed || echo || strings.TrimSpace(text) == "" {
		return
	}
	if len(text) > maxClipboardText {
		s.activity("A copied text was larger than 64 KB, so it was not synced")
		return
	}
	machines, err := s.opt.Relay.Targets(ctx)
	if err != nil {
		s.opt.Log.Debug("Link Send could not list this account's machines", "err", err)
		return
	}
	sent := 0
	for _, machine := range machines {
		if machine.PublicKey.Kty != "EC" || machine.PublicKey.Crv != "P-256" || machine.PublicKey.X == "" || machine.PublicKey.Y == "" {
			continue
		}
		sealed, err := lockeropen.Seal(PackKind("clipboard.txt", "text/plain;charset=utf-8", KindClipboard, []byte(text)),
			lockeropen.Subject{Type: "link", ID: machine.ID},
			lockeropen.JWK{Kty: machine.PublicKey.Kty, Crv: machine.PublicKey.Crv, X: machine.PublicKey.X, Y: machine.PublicKey.Y}, lockeropen.SealOptions{})
		if err != nil {
			s.opt.Log.Debug("a clipboard item could not be sealed", "machine", machine.ID, "err", err)
			continue
		}
		if s.clipboardHeld() {
			// The window took a hold while the clipboard was read or the machines were listed: this is its text.
			break
		}
		if err := s.opt.Relay.Send(ctx, machine.ID, base64.StdEncoding.EncodeToString(sealed)); err != nil {
			s.opt.Log.Debug("a clipboard item was not sent", "machine", machine.ID, "err", err)
			continue
		}
		sent++
	}
	if sent > 0 {
		s.activity("Synced this computer's clipboard to " + plural(sent, "other machine", "other machines"))
	}
}

func orMachine(name string) string {
	if strings.TrimSpace(name) == "" {
		return "your other machine"
	}
	return name
}

func baseName(path string) string {
	if i := strings.LastIndexAny(path, `/\`); i >= 0 {
		return path[i+1:]
	}
	return path
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}
