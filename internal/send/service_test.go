package send

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/lockeropen"
)

var (
	testMachine  = "lnk_" + "01JAB2C3D4E5F6G7H8J9K0MNPQ"
	peerMachine  = "lnk_" + "01JAB2C3D4E5F6G7H8J9K0MNPR"
	otherMachine = "lnk_" + "OTHER"
)

type fakeRelay struct {
	targets    []Machine
	items      []Item
	envelopes  map[string]string
	accepted   []string
	completed  []string
	sent       []sentItem
	targetsErr error
	// onTargets runs while the machines are listed, as a slow relay answer during which the window may act.
	onTargets func()
}

type sentItem struct{ target, envelope string }

func (f *fakeRelay) Targets(context.Context) ([]Machine, error) {
	if f.onTargets != nil {
		f.onTargets()
	}
	if f.targetsErr != nil {
		return nil, f.targetsErr
	}
	return f.targets, nil
}
func (f *fakeRelay) Inbox(context.Context) ([]Item, error) { return f.items, nil }
func (f *fakeRelay) Accept(_ context.Context, id string) (string, error) {
	f.accepted = append(f.accepted, id)
	envelope, ok := f.envelopes[id]
	if !ok {
		return "", errors.New("not waiting")
	}
	return envelope, nil
}
func (f *fakeRelay) Complete(_ context.Context, id string) error {
	f.completed = append(f.completed, id)
	return nil
}
func (f *fakeRelay) Send(_ context.Context, target, envelope string) error {
	f.sent = append(f.sent, sentItem{target: target, envelope: envelope})
	return nil
}

type fakeDirect struct {
	items     []Incoming
	accepted  []string
	completed []string
}

func (f *fakeDirect) Items() []Incoming { return f.items }
func (f *fakeDirect) Accept(id string) (string, error) {
	f.accepted = append(f.accepted, id)
	for _, item := range f.items {
		if item.ID == id {
			return item.Envelope, nil
		}
	}
	return "", errors.New("not waiting")
}
func (f *fakeDirect) Complete(id string) error {
	f.completed = append(f.completed, id)
	return nil
}

// fakeClipboard keeps what is written unless lose is set: then the write "succeeds" but the clipboard keeps its text,
// the way a clipboard tool that exits 0 without owning the selection does.
type fakeClipboard struct {
	text   string
	writes []string
	lose   bool
	// onRead runs while the clipboard is read, as the window acting in the middle of that read.
	onRead func()
	// onWrite runs while a write is still on its way, as the window acting in the middle of it.
	onWrite func()
	// readErr makes every read fail, as a Linux desktop without wl-clipboard, xclip or xsel.
	readErr error
}

func (f *fakeClipboard) Read(context.Context) (string, error) {
	if f.onRead != nil {
		f.onRead()
	}
	if f.readErr != nil {
		return "", f.readErr
	}
	return f.text, nil
}
func (f *fakeClipboard) Write(_ context.Context, text string) error {
	if hook := f.onWrite; hook != nil {
		f.onWrite = nil
		hook()
	}
	f.writes = append(f.writes, text)
	if !f.lose {
		f.text = text
	}
	return nil
}

// countingClipboard has a change count like macOS and Windows. A lost write leaves the count where it was even when
// the text happens to match.
type countingClipboard struct {
	fakeClipboard
	count uint64
	// onCount runs while the count is read; countErr makes every read after the first fail, as a count tool that
	// times out after the write.
	onCount  func()
	countErr error
	counted  int
}

func (f *countingClipboard) Write(ctx context.Context, text string) error {
	if err := f.fakeClipboard.Write(ctx, text); err != nil {
		return err
	}
	if !f.lose {
		f.count++
	}
	return nil
}
func (f *countingClipboard) ChangeCount(context.Context) (uint64, error) {
	f.counted++
	if f.onCount != nil {
		f.onCount()
	}
	if f.countErr != nil && f.counted > 1 {
		return 0, f.countErr
	}
	return f.count, nil
}

func lockerJWK(key JWK) lockeropen.JWK {
	return lockeropen.JWK{Kty: key.Kty, Crv: key.Crv, X: key.X, Y: key.Y, D: key.D}
}

func testSealed(t *testing.T, key JWK, machine, kind, name string, data []byte) string {
	t.Helper()
	envelope, err := lockeropen.Seal(PackKind(name, "text/plain;charset=utf-8", kind, data),
		lockeropen.Subject{Type: "link", ID: machine}, lockerJWK(key), lockeropen.SealOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(envelope)
}

func serviceKey(t *testing.T) JWK {
	t.Helper()
	key, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func serviceFor(t *testing.T, key JWK, relay Relay, direct Direct, settings Settings, clipboard Clipboard) (*Service, string) {
	t.Helper()
	downloads := t.TempDir()
	service := NewService(ServiceOptions{
		Relay: relay, Direct: direct, Key: key, Principal: testMachine,
		Downloads: downloads, Clipboard: clipboard,
		Settings: func() Settings { return settings },
	})
	return service, downloads
}

func TestAutoAcceptSavesAFileWithoutTheWindow(t *testing.T) {
	key, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	envelope := testSealed(t, key, testMachine, KindFile, "report.txt", []byte("quarterly numbers"))
	relay := &fakeRelay{
		items:     []Item{{ID: "snd_0123456789abcdef0123456789abcdef", SenderName: "Laptop", Bytes: int64(len(envelope))}},
		envelopes: map[string]string{"snd_0123456789abcdef0123456789abcdef": envelope},
	}
	downloads := t.TempDir()
	service := NewService(ServiceOptions{
		Relay: relay, Key: key, Principal: testMachine, Downloads: downloads,
		Settings: func() Settings { return Settings{AutoAccept: true} },
	})
	service.poll(context.Background())
	b, err := os.ReadFile(filepath.Join(downloads, "report.txt"))
	if err != nil || string(b) != "quarterly numbers" {
		t.Fatalf("saved file = %q, %v", b, err)
	}
	if len(relay.completed) != 1 {
		t.Fatalf("completed = %v", relay.completed)
	}
	service.poll(context.Background())
	entries, _ := os.ReadDir(downloads)
	if len(entries) != 1 || len(relay.completed) != 1 {
		t.Fatalf("a second poll saved the item again: %d files, completed %v", len(entries), relay.completed)
	}
}

func TestAutoAcceptOffLeavesAFileWaiting(t *testing.T) {
	key, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	envelope := testSealed(t, key, testMachine, KindFile, "report.txt", []byte("kept for later"))
	relay := &fakeRelay{
		items:     []Item{{ID: "snd_0123456789abcdef0123456789abcdef", SenderName: "Laptop", Bytes: int64(len(envelope))}},
		envelopes: map[string]string{"snd_0123456789abcdef0123456789abcdef": envelope},
	}
	settings := Settings{}
	service, downloads := serviceFor(t, serviceKey(t), relay, nil, settings, nil)
	service.opt.Settings = func() Settings { return settings }
	service.poll(context.Background())
	if len(relay.accepted) != 0 || len(relay.completed) != 0 {
		t.Fatalf("auto-accept off accepted %v, completed %v", relay.accepted, relay.completed)
	}
	if entries, _ := os.ReadDir(downloads); len(entries) != 0 {
		t.Fatalf("auto-accept off saved %d files", len(entries))
	}
}

func TestClipboardOffDoesNotConsumeAClipboardItem(t *testing.T) {
	key, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	envelope := testSealed(t, key, testMachine, KindClipboard, "clipboard.txt", []byte("copied text"))
	relay := &fakeRelay{
		items:     []Item{{ID: "snd_0123456789abcdef0123456789abcdef", SenderName: "Laptop", Bytes: int64(len(envelope))}},
		envelopes: map[string]string{"snd_0123456789abcdef0123456789abcdef": envelope},
	}
	clip := &fakeClipboard{}
	service, _ := serviceFor(t, key, relay, nil, Settings{AutoAccept: true}, clip)
	service.poll(context.Background())
	if len(clip.writes) != 0 {
		t.Fatalf("clipboard switch off wrote %q", clip.writes)
	}
	if len(relay.completed) != 0 {
		t.Fatalf("clipboard switch off completed the item: %v", relay.completed)
	}
}

func TestClipboardOnPutsReceivedTextOnTheClipboard(t *testing.T) {
	key, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	envelope := testSealed(t, key, testMachine, KindClipboard, "clipboard.txt", []byte("from the desktop"))
	relay := &fakeRelay{
		items:     []Item{{ID: "snd_0123456789abcdef0123456789abcdef", SenderName: "Desktop", Bytes: int64(len(envelope))}},
		envelopes: map[string]string{"snd_0123456789abcdef0123456789abcdef": envelope},
	}
	clip := &fakeClipboard{}
	service, _ := serviceFor(t, key, relay, nil, Settings{AutoAccept: true, Clipboard: true}, clip)
	service.poll(context.Background())
	if len(clip.writes) != 1 || clip.writes[0] != "from the desktop" {
		t.Fatalf("clipboard writes = %v", clip.writes)
	}
	if len(relay.completed) != 1 {
		t.Fatalf("completed = %v", relay.completed)
	}
}

func TestClipboardSyncSealsCopiedTextForEachMachine(t *testing.T) {
	targetKey, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	relay := &fakeRelay{targets: []Machine{{
		ID: peerMachine, Name: "Desktop", PublicKey: Public(targetKey),
	}}}
	clip := &fakeClipboard{text: "before"}
	service, _ := serviceFor(t, serviceKey(t), relay, nil, Settings{Clipboard: true}, clip)
	service.syncClipboard(context.Background()) // prime: the first text is never sent
	clip.text = "copy this"
	service.syncClipboard(context.Background())
	if len(relay.sent) != 1 {
		t.Fatalf("sent = %v", relay.sent)
	}
	raw, err := base64.StdEncoding.DecodeString(relay.sent[0].envelope)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := lockeropen.Open(raw, lockerJWK(targetKey), lockeropen.Subject{Type: "link", ID: peerMachine})
	if err != nil {
		t.Fatal(err)
	}
	packed, err := Unpack(plain)
	if err != nil || packed.Kind != KindClipboard || string(packed.Data) != "copy this" {
		t.Fatalf("packed = %#v, %v", packed, err)
	}
}

func TestClipboardEchoFromAnotherMachineIsNotSentBack(t *testing.T) {
	relay := &fakeRelay{targets: []Machine{{
		ID: peerMachine, Name: "Desktop",
		PublicKey: JWK{Kty: "EC", Crv: "P-256", X: "x", Y: "y"},
	}}}
	clip := &fakeClipboard{text: "same"}
	service, _ := serviceFor(t, serviceKey(t), relay, nil, Settings{Clipboard: true}, clip)
	service.syncClipboard(context.Background())
	service.mu.Lock()
	service.clipKnown = "same"
	service.mu.Unlock()
	service.syncClipboard(context.Background())
	if len(relay.sent) != 0 {
		t.Fatalf("an echoed clipboard was sent back: %v", relay.sent)
	}
}

func TestDirectItemFromAnotherAccountStaysForAPerson(t *testing.T) {
	key, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	envelope := testSealed(t, key, testMachine, KindFile, "granted.txt", []byte("from someone else"))
	direct := &fakeDirect{items: []Incoming{{ID: "lan_0123456789abcdef0123456789abcdef", Sender: otherMachine, SenderName: "Jo's laptop", Envelope: envelope}}}
	relay := &fakeRelay{} // the sender is not one of this account's own machines
	service, downloads := serviceFor(t, key, relay, direct, Settings{AutoAccept: true}, nil)
	service.poll(context.Background())
	if len(direct.accepted) != 0 || len(direct.completed) != 0 {
		t.Fatalf("a granted item was auto-accepted: %v", direct.accepted)
	}
	if entries, _ := os.ReadDir(downloads); len(entries) != 0 {
		t.Fatalf("a granted item was saved: %d files", len(entries))
	}
}

func TestOwnDirectItemIsAutoAccepted(t *testing.T) {
	key, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	envelope := testSealed(t, key, testMachine, KindFile, "from-phone.txt", []byte("hello"))
	direct := &fakeDirect{items: []Incoming{{ID: "lan_0123456789abcdef0123456789abcdef", Sender: peerMachine, SenderName: "Phone", Envelope: envelope}}}
	relay := &fakeRelay{targets: []Machine{{ID: peerMachine, Name: "Phone"}}}
	service, downloads := serviceFor(t, key, relay, direct, Settings{AutoAccept: true}, nil)
	service.poll(context.Background())
	b, err := os.ReadFile(filepath.Join(downloads, "from-phone.txt"))
	if err != nil || string(b) != "hello" {
		t.Fatalf("saved = %q, %v", b, err)
	}
	if len(direct.completed) != 1 {
		t.Fatalf("completed = %v", direct.completed)
	}
}

func TestServiceWithoutSwitchesDoesNothing(t *testing.T) {
	relay := &fakeRelay{items: []Item{{ID: "snd_0123456789abcdef0123456789abcdef", Bytes: 10}}}
	service, _ := serviceFor(t, serviceKey(t), relay, nil, Settings{}, nil)
	service.poll(context.Background())
	if len(relay.accepted) != 0 || len(relay.completed) != 0 {
		t.Fatalf("nothing should be touched with both switches off: %v %v", relay.accepted, relay.completed)
	}
}

func TestClipboardSettingsStartOff(t *testing.T) {
	if DefaultSettings() != (Settings{}) {
		t.Fatalf("default settings = %#v, want both off", DefaultSettings())
	}
}

func TestSealedItemKeepsItsKind(t *testing.T) {
	if got := strings.TrimSpace(KindClipboard); got != "clipboard" {
		t.Fatalf("kind = %q", got)
	}
}

func TestClipboardOnlyOpensASmallItemOnceAndLeavesAFile(t *testing.T) {
	key, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	envelope := testSealed(t, key, testMachine, KindFile, "tiny.txt", []byte("small file"))
	relay := &fakeRelay{
		items:     []Item{{ID: "snd_0123456789abcdef0123456789abcdef", SenderName: "Laptop", Bytes: int64(len(envelope))}},
		envelopes: map[string]string{"snd_0123456789abcdef0123456789abcdef": envelope},
	}
	settings := Settings{Clipboard: true}
	service, downloads := serviceFor(t, key, relay, nil, settings, &fakeClipboard{})
	service.opt.Settings = func() Settings { return settings }
	service.poll(context.Background())
	service.poll(context.Background())
	if len(relay.accepted) != 1 {
		t.Fatalf("a small file was accepted %d times, want once", len(relay.accepted))
	}
	if len(relay.completed) != 0 {
		t.Fatalf("auto-accept off completed %v", relay.completed)
	}
	if entries, _ := os.ReadDir(downloads); len(entries) != 0 {
		t.Fatalf("auto-accept off saved %d files", len(entries))
	}
	settings.AutoAccept = true
	service.poll(context.Background())
	if b, err := os.ReadFile(filepath.Join(downloads, "tiny.txt")); err != nil || string(b) != "small file" {
		t.Fatalf("after auto-accept was turned on, saved = %q, %v", b, err)
	}
}

func TestLargeItemIsNotOpenedWhileOnlyClipboardIsOn(t *testing.T) {
	relay := &fakeRelay{
		items:     []Item{{ID: "snd_0123456789abcdef0123456789abcdef", SenderName: "Laptop", Bytes: int64(maxClipboardEnvelope + 1)}},
		envelopes: map[string]string{"snd_0123456789abcdef0123456789abcdef": "not fetched"},
	}
	service, _ := serviceFor(t, serviceKey(t), relay, nil, Settings{Clipboard: true}, &fakeClipboard{})
	service.poll(context.Background())
	if len(relay.accepted) != 0 {
		t.Fatalf("a large item was accepted just to check its kind: %v", relay.accepted)
	}
}

func clipboardItem(t *testing.T, key JWK, text string) *fakeRelay {
	t.Helper()
	envelope := testSealed(t, key, testMachine, KindClipboard, "clipboard.txt", []byte(text))
	return &fakeRelay{
		items:     []Item{{ID: "snd_0123456789abcdef0123456789abcdef", SenderName: "Desktop", Bytes: int64(len(envelope))}},
		envelopes: map[string]string{"snd_0123456789abcdef0123456789abcdef": envelope},
	}
}

// A received clipboard item is finished only when the clipboard's change count advanced; text that is already there
// does not count as delivered when the write itself was lost.
func TestClipboardItemFinishesOnlyWhenTheChangeCountAdvanced(t *testing.T) {
	key := serviceKey(t)
	relay := clipboardItem(t, key, "from the desktop")
	clip := &countingClipboard{fakeClipboard: fakeClipboard{text: "from the desktop", lose: true}, count: 7}
	service, _ := serviceFor(t, key, relay, nil, Settings{Clipboard: true}, clip)
	service.poll(context.Background())
	if len(clip.writes) != 1 || len(relay.completed) != 0 {
		t.Fatalf("a lost write was finished: writes %v completed %v", clip.writes, relay.completed)
	}

	relay = clipboardItem(t, key, "from the desktop")
	clip = &countingClipboard{count: 7}
	service, _ = serviceFor(t, key, relay, nil, Settings{Clipboard: true}, clip)
	service.poll(context.Background())
	if clip.count != 8 || len(relay.completed) != 1 {
		t.Fatalf("count %d completed %v", clip.count, relay.completed)
	}
}

// Without a change count (the X11 and Wayland tools) the text has to read back.
func TestClipboardItemWithoutACountFinishesOnlyWhenItReadsBack(t *testing.T) {
	key := serviceKey(t)
	relay := clipboardItem(t, key, "from the desktop")
	clip := &fakeClipboard{text: "older", lose: true}
	service, _ := serviceFor(t, key, relay, nil, Settings{Clipboard: true}, clip)
	service.poll(context.Background())
	if len(clip.writes) != 1 || len(relay.completed) != 0 {
		t.Fatalf("a lost write was finished: writes %v completed %v", clip.writes, relay.completed)
	}
}

// While the window moves clipboard text by hand, the daemon neither syncs the clipboard nor writes to it; afterwards
// the text that was moved is not sent again, and the next copy is.
func TestManualClipboardTransferPausesSync(t *testing.T) {
	targetKey := serviceKey(t)
	key := serviceKey(t)
	relay := clipboardItem(t, key, "from the desktop")
	relay.targets = []Machine{{ID: peerMachine, Name: "Desktop", PublicKey: Public(targetKey)}}
	clip := &fakeClipboard{text: "before"}
	service, _ := serviceFor(t, key, relay, nil, Settings{Clipboard: true}, clip)
	ctx := context.Background()
	service.syncClipboard(ctx)

	hold, err := service.HoldClipboard()
	if err != nil || !strings.HasPrefix(hold, "clh_") {
		t.Fatalf("hold = %q, %v", hold, err)
	}
	clip.text = "pasted by the window"
	service.syncClipboard(ctx)
	service.poll(ctx)
	if len(relay.sent) != 0 || len(clip.writes) != 0 || len(relay.completed) != 0 {
		t.Fatalf("sync ran during a manual transfer: sent %d writes %v completed %v", len(relay.sent), clip.writes, relay.completed)
	}
	if !service.ReleaseClipboard(hold) || service.ReleaseClipboard(hold) {
		t.Fatal("a hold ends once, and only once")
	}
	service.syncClipboard(ctx)
	if len(relay.sent) != 0 {
		t.Fatalf("the text the window moved was sent again: %v", relay.sent)
	}
	clip.text = "copied later"
	service.syncClipboard(ctx)
	if len(relay.sent) != 1 {
		t.Fatalf("a copy after the transfer was not synced: %v", relay.sent)
	}
	service.poll(ctx)
	if len(relay.completed) != 1 {
		t.Fatalf("the waiting item was not received after the transfer: %v", relay.completed)
	}
}

// A hold ends by itself, a late release cannot end a newer hold, and the number of holds is bounded.
func TestClipboardHoldIsLeasedFencedAndBounded(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	service := NewService(ServiceOptions{Clipboard: &fakeClipboard{}, Now: func() time.Time { return now }})
	old, err := service.HoldClipboard()
	if err != nil || !service.clipboardHeld() {
		t.Fatalf("hold = %q, %v", old, err)
	}
	now = now.Add(clipboardHoldLease)
	if service.clipboardHeld() {
		t.Fatal("a hold outlived its lease")
	}
	fresh, err := service.HoldClipboard()
	if err != nil || fresh == old {
		t.Fatalf("hold = %q, %v", fresh, err)
	}
	if service.ReleaseClipboard(old) || !service.clipboardHeld() {
		t.Fatal("a late release ended a newer hold")
	}
	for i := 1; i < maxClipboardHolds; i++ {
		if _, err := service.HoldClipboard(); err != nil {
			t.Fatalf("hold %d: %v", i, err)
		}
	}
	if _, err := service.HoldClipboard(); !errors.Is(err, ErrTooManyHolds) {
		t.Fatalf("hold past the limit: %v", err)
	}
}

// The window's Accept may wait 45 s on each relay call, longer than one lease. While the window renews its hold, the
// text it then puts on the clipboard is not synced to every other machine; a hung transfer still ends at the limit,
// and a hold that ended cannot be renewed back.
func TestClipboardHoldOutlastsASlowRelayOnlyWhileRenewed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	targetKey := serviceKey(t)
	relay := &fakeRelay{targets: []Machine{{ID: peerMachine, Name: "Desktop", PublicKey: Public(targetKey)}}}
	clip := &fakeClipboard{text: "before"}
	service := NewService(ServiceOptions{Relay: relay, Key: serviceKey(t), Principal: testMachine, Clipboard: clip,
		Settings: func() Settings { return Settings{Clipboard: true} }, Now: func() time.Time { return now }})
	ctx := context.Background()
	service.syncClipboard(ctx)

	hold, err := service.HoldClipboard()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ { // the relay answers the window's accept after 40 s; the window renews every 10 s
		now = now.Add(10 * time.Second)
		if !service.RenewClipboard(hold) {
			t.Fatalf("renewal %d of a running hold was refused", i)
		}
		service.syncClipboard(ctx)
	}
	clip.text = "from the desktop"
	service.syncClipboard(ctx)
	if !service.ReleaseClipboard(hold) {
		t.Fatal("the renewed hold had already ended")
	}
	service.syncClipboard(ctx)
	if len(relay.sent) != 0 {
		t.Fatalf("the text the window received was synced again: %d sends", len(relay.sent))
	}

	hung, err := service.HoldClipboard()
	if err != nil {
		t.Fatal(err)
	}
	for elapsed := time.Duration(0); elapsed < clipboardHoldLimit; elapsed += 10 * time.Second {
		now = now.Add(10 * time.Second)
		service.RenewClipboard(hung)
	}
	if service.clipboardHeld() || service.RenewClipboard(hung) {
		t.Fatal("a hold renewed forever outlived its limit")
	}

	lapsed, err := service.HoldClipboard()
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(clipboardHoldLease)
	if service.RenewClipboard(lapsed) || service.clipboardHeld() {
		t.Fatal("a hold that ran out was renewed back")
	}
}

// A write that landed but could not be confirmed (the count tool failed after it) leaves the item waiting, and the text
// it put on the clipboard is still known as received: the next sync does not send it back out to every machine.
func TestUnconfirmedClipboardWriteIsNotSentBackOut(t *testing.T) {
	key := serviceKey(t)
	relay := clipboardItem(t, key, "from the desktop")
	relay.targets = []Machine{{ID: peerMachine, Name: "Desktop", PublicKey: Public(serviceKey(t))}}
	clip := &countingClipboard{fakeClipboard: fakeClipboard{text: "before"}, count: 7, countErr: errors.New("osascript timed out")}
	service, _ := serviceFor(t, key, relay, nil, Settings{Clipboard: true}, clip)
	ctx := context.Background()
	service.syncClipboard(ctx)
	service.poll(ctx)
	if clip.text != "from the desktop" || len(relay.completed) != 0 {
		t.Fatalf("clipboard %q completed %v", clip.text, relay.completed)
	}
	service.syncClipboard(ctx)
	if len(relay.sent) != 0 {
		t.Fatalf("received text was sent back out as a copy made here: %d sends", len(relay.sent))
	}
}

// The window can take a hold while the daemon is already reading the clipboard or listing machines; the daemon checks
// again before it sends, so the text the window is moving by hand does not go out twice.
func TestHoldTakenDuringASyncStopsItsSend(t *testing.T) {
	for _, during := range []string{"read", "targets"} {
		t.Run(during, func(t *testing.T) {
			relay := &fakeRelay{targets: []Machine{{ID: peerMachine, Name: "Desktop", PublicKey: Public(serviceKey(t))}}}
			clip := &fakeClipboard{text: "before"}
			service, _ := serviceFor(t, serviceKey(t), relay, nil, Settings{Clipboard: true}, clip)
			ctx := context.Background()
			service.syncClipboard(ctx)
			clip.text = "sent by the window"
			var hold string
			take := func() {
				if hold == "" {
					hold, _ = service.HoldClipboard()
				}
			}
			if during == "read" {
				clip.onRead = take
			} else {
				relay.onTargets = take
			}
			service.syncClipboard(ctx)
			if hold == "" || len(relay.sent) != 0 {
				t.Fatalf("hold %q, sent %d during a manual transfer", hold, len(relay.sent))
			}
			clip.onRead, relay.onTargets = nil, nil
			service.ReleaseClipboard(hold)
			service.syncClipboard(ctx)
			if len(relay.sent) != 0 {
				t.Fatalf("the window's text was sent again after its hold: %d", len(relay.sent))
			}
		})
	}
}

// The window can take a hold while the daemon reads the clipboard's count before a write; the daemon checks again and
// does not write over what the window is putting there. The item is received after the hold.
func TestHoldTakenBeforeAWriteStopsIt(t *testing.T) {
	key := serviceKey(t)
	relay := clipboardItem(t, key, "from the desktop")
	clip := &countingClipboard{fakeClipboard: fakeClipboard{text: "before"}, count: 7}
	service, _ := serviceFor(t, key, relay, nil, Settings{AutoAccept: true, Clipboard: true}, clip)
	var hold string
	clip.onCount = func() {
		if hold == "" {
			hold, _ = service.HoldClipboard()
		}
	}
	ctx := context.Background()
	service.poll(ctx)
	if hold == "" || len(clip.writes) != 0 || len(relay.completed) != 0 {
		t.Fatalf("hold %q: wrote %v completed %v during a manual transfer", hold, clip.writes, relay.completed)
	}
	clip.onCount = nil
	service.ReleaseClipboard(hold)
	service.poll(ctx)
	if len(clip.writes) != 1 || len(relay.completed) != 1 {
		t.Fatalf("after the hold: wrote %v completed %v", clip.writes, relay.completed)
	}
}

// The window's own Accept writes received text with the browser and finishes the item only on the daemon's yes. A
// write the browser called done but that never reached the clipboard is a no, even when the clipboard already showed
// that text; a check of a write never announced, or announced in another hold, is never a yes.
func TestWindowAcceptFinishesOnlyWhenTheClipboardChanged(t *testing.T) {
	ctx := context.Background()
	clip := &countingClipboard{fakeClipboard: fakeClipboard{text: "hello"}, count: 7}
	service := NewService(ServiceOptions{Clipboard: clip})
	hold, err := service.HoldClipboard()
	if err != nil {
		t.Fatal(err)
	}
	other, _ := service.HoldClipboard()
	if ok, err := service.ClipboardLanded(ctx, hold, "hello"); ok || !errors.Is(err, errNotMarked) {
		t.Fatalf("a write never announced: %v, %v", ok, err)
	}
	if err := service.MarkClipboard(ctx, other); err != nil {
		t.Fatal(err)
	}
	if ok, err := service.ClipboardLanded(ctx, hold, "hello"); ok || !errors.Is(err, errNotMarked) {
		t.Fatalf("a write announced in another hold: %v, %v", ok, err)
	}
	// That other write was never checked; until its hold ends it may still land, and would overlap the ones below.
	service.ReleaseClipboard(other)
	if err := service.MarkClipboard(ctx, hold); err != nil {
		t.Fatal(err)
	}
	clip.lose = true
	_ = clip.Write(ctx, "hello") // the browser's write, lost
	if ok, err := service.ClipboardLanded(ctx, hold, "hello"); ok || err != nil {
		t.Fatalf("a lost write with the same text on the clipboard: %v, %v", ok, err)
	}
	if err := service.MarkClipboard(ctx, hold); err != nil {
		t.Fatal(err)
	}
	clip.lose = false
	_ = clip.Write(ctx, "hello")
	if ok, err := service.ClipboardLanded(ctx, hold, "hello"); !ok || err != nil {
		t.Fatalf("a write that advanced the count: %v, %v", ok, err)
	}

	// A count that cannot be read after the write is a no, not a yes.
	failing := &countingClipboard{fakeClipboard: fakeClipboard{text: "old"}, countErr: errors.New("osascript timed out")}
	service = NewService(ServiceOptions{Clipboard: failing})
	hold, _ = service.HoldClipboard()
	if err := service.MarkClipboard(ctx, hold); err != nil {
		t.Fatal(err)
	}
	_ = failing.Write(ctx, "new")
	if ok, err := service.ClipboardLanded(ctx, hold, "new"); ok || err != nil {
		t.Fatalf("an unreadable count after the write: %v, %v", ok, err)
	}

	// Without a count (X11, Wayland) the text has to read back the same.
	plain := &fakeClipboard{text: "old", lose: true}
	service = NewService(ServiceOptions{Clipboard: plain})
	hold, _ = service.HoldClipboard()
	if err := service.MarkClipboard(ctx, hold); err != nil {
		t.Fatal(err)
	}
	_ = plain.Write(ctx, "new")
	if ok, _ := service.ClipboardLanded(ctx, hold, "new"); ok {
		t.Fatal("a lost write read back as landed")
	}
	plain.lose = false
	_ = plain.Write(ctx, "new")
	if ok, err := service.ClipboardLanded(ctx, hold, "new"); !ok || err != nil {
		t.Fatalf("a write that reads back: %v, %v", ok, err)
	}
}

// Once the window's hold ended, the daemon's own sync may write the clipboard and advance the count: a check that
// arrives late, or that was still reading when the hold ended, is ErrHoldEnded and never finishes the item.
func TestWindowAcceptCheckIsFencedByItsHold(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	clip := &countingClipboard{fakeClipboard: fakeClipboard{text: "old"}, count: 1}
	service := NewService(ServiceOptions{Clipboard: clip, Now: func() time.Time { return now }})

	hold, _ := service.HoldClipboard()
	if err := service.MarkClipboard(ctx, hold); err != nil {
		t.Fatal(err)
	}
	_ = clip.Write(ctx, "new")
	now = now.Add(clipboardHoldLease)
	if ok, err := service.ClipboardLanded(ctx, hold, "new"); ok || !errors.Is(err, ErrHoldEnded) {
		t.Fatalf("a check after the hold ended: %v, %v", ok, err)
	}
	if err := service.MarkClipboard(ctx, hold); !errors.Is(err, ErrHoldEnded) {
		t.Fatalf("announcing a write in an ended hold: %v", err)
	}

	hold, _ = service.HoldClipboard()
	if err := service.MarkClipboard(ctx, hold); err != nil {
		t.Fatal(err)
	}
	_ = clip.Write(ctx, "newer")
	clip.onCount = func() { now = now.Add(clipboardHoldLease) } // the hold runs out while the count is read
	if ok, err := service.ClipboardLanded(ctx, hold, "newer"); ok || !errors.Is(err, ErrHoldEnded) {
		t.Fatalf("a check whose hold ended while it read: %v, %v", ok, err)
	}

	clip.onCount = nil
	hold, _ = service.HoldClipboard()
	clip.onCount = func() { service.ReleaseClipboard(hold) } // released while the count before the write is read
	if err := service.MarkClipboard(ctx, hold); !errors.Is(err, ErrHoldEnded) {
		t.Fatalf("a write announced while its hold was released: %v", err)
	}
}

// Two Accepts in the window at once each announce a write and each ask. When only the first write lands, the count
// moved for both: the second must not take the first one's change as its own and tell its sender the text arrived.
// Neither check can tell the two writes apart, so neither is a yes; the same Accept alone afterwards is.
func TestTwoWindowAcceptsAtOnceDoNotTakeEachOthersChange(t *testing.T) {
	ctx := context.Background()
	clip := &countingClipboard{fakeClipboard: fakeClipboard{text: "old"}, count: 5}
	service := NewService(ServiceOptions{Clipboard: clip})
	first, _ := service.HoldClipboard()
	second, _ := service.HoldClipboard()
	if err := service.MarkClipboard(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := service.MarkClipboard(ctx, second); err != nil {
		t.Fatal(err)
	}
	_ = clip.Write(ctx, "one") // the first Accept's write lands
	clip.lose = true
	_ = clip.Write(ctx, "two") // the second Accept's write is lost
	if ok, err := service.ClipboardLanded(ctx, second, "two"); ok || err != nil {
		t.Fatalf("the second Accept took the first one's change: %v, %v", ok, err)
	}
	if ok, err := service.ClipboardLanded(ctx, first, "one"); ok || err != nil {
		t.Fatalf("a write that overlapped another one was a yes: %v, %v", ok, err)
	}
	service.ReleaseClipboard(first)
	service.ReleaseClipboard(second)

	// Announced after the other one already asked: the two did not overlap, and each answer is its own.
	clip.lose = false
	first, _ = service.HoldClipboard()
	_ = service.MarkClipboard(ctx, first)
	_ = clip.Write(ctx, "one")
	if ok, err := service.ClipboardLanded(ctx, first, "one"); !ok || err != nil {
		t.Fatalf("a write alone: %v, %v", ok, err)
	}
	second, _ = service.HoldClipboard()
	_ = service.MarkClipboard(ctx, second)
	clip.lose = true
	_ = clip.Write(ctx, "two")
	if ok, err := service.ClipboardLanded(ctx, second, "two"); ok || err != nil {
		t.Fatalf("a lost write after another one: %v, %v", ok, err)
	}
}

// The daemon's own write and a window Accept can still cross: the daemon checked that no hold was running, and the
// window took one and announced its write while the daemon's write was on its way. Each count change could be the
// other's, so neither the window nor the daemon finishes its item on it.
func TestDaemonAndWindowWritesAtOnceDoNotTakeEachOthersChange(t *testing.T) {
	ctx := context.Background()
	key := serviceKey(t)

	// The daemon's write lands, the window's is lost: the window must not say its text arrived.
	relay := clipboardItem(t, key, "from the desktop")
	clip := &countingClipboard{fakeClipboard: fakeClipboard{text: "before"}, count: 7}
	service, _ := serviceFor(t, key, relay, nil, Settings{Clipboard: true}, clip)
	var hold string
	clip.onWrite = func() {
		hold, _ = service.HoldClipboard()
		if err := service.MarkClipboard(ctx, hold); err != nil {
			t.Error(err)
		}
	}
	service.poll(ctx)
	if hold == "" || len(clip.writes) != 1 {
		t.Fatalf("hold %q writes %v", hold, clip.writes)
	}
	clip.lose = true
	_ = clip.Write(ctx, "from the window") // the window's write, lost
	if ok, err := service.ClipboardLanded(ctx, hold, "from the window"); ok || err != nil {
		t.Fatalf("the window took the daemon's change as its own: %v, %v", ok, err)
	}

	// The window's write lands, the daemon's is lost: the daemon must not finish its item.
	relay = clipboardItem(t, key, "from the desktop")
	clip = &countingClipboard{fakeClipboard: fakeClipboard{text: "before"}, count: 7}
	service, _ = serviceFor(t, key, relay, nil, Settings{Clipboard: true}, clip)
	clip.onWrite = func() {
		hold, _ := service.HoldClipboard()
		_ = service.MarkClipboard(ctx, hold)
		_ = clip.Write(ctx, "from the window") // lands
		clip.lose = true                       // and the daemon's own write, still on its way, is lost
	}
	service.poll(ctx)
	if len(relay.completed) != 0 {
		t.Fatalf("the daemon finished its item on the window's change: completed %v, clipboard %q", relay.completed, clip.text)
	}
}

// On a Linux desktop without wl-clipboard, xclip or xsel Link cannot look at the clipboard at all. The window's
// Accept is then told the write was not checked (so it saves the text as a file, which finishes the item honestly),
// not "try again", which would leave the item waiting however often the person clicks.
func TestWindowAcceptWithAClipboardLinkCannotReadIsUnchecked(t *testing.T) {
	ctx := context.Background()
	clip := &fakeClipboard{readErr: errors.New("wl-clipboard or xclip is not available on this computer")}
	service := NewService(ServiceOptions{Clipboard: clip})
	hold, _ := service.HoldClipboard()
	if err := service.MarkClipboard(ctx, hold); err != nil {
		t.Fatal(err)
	}
	if ok, err := service.ClipboardLanded(ctx, hold, "hello"); ok || !errors.Is(err, ErrClipboardUnchecked) {
		t.Fatalf("a clipboard Link cannot read: %v, %v", ok, err)
	}
	// The window's panel knows this answer by its Unchecked method, without importing this package.
	var unchecked interface{ Unchecked() bool }
	if !errors.As(ErrClipboardUnchecked, &unchecked) || !unchecked.Unchecked() {
		t.Fatal("ErrClipboardUnchecked does not say Unchecked to the panel")
	}
	// Once the hold ended it is still never more than ErrHoldEnded.
	service.ReleaseClipboard(hold)
	if ok, err := service.ClipboardLanded(ctx, hold, "hello"); ok || !errors.Is(err, ErrHoldEnded) {
		t.Fatalf("after the hold: %v, %v", ok, err)
	}
	// A clipboard with a count whose read after the write fails stays a plain no: that one is worth another try.
	counting := &countingClipboard{fakeClipboard: fakeClipboard{text: "old"}, countErr: errors.New("osascript timed out")}
	service = NewService(ServiceOptions{Clipboard: counting})
	hold, _ = service.HoldClipboard()
	_ = service.MarkClipboard(ctx, hold)
	if ok, err := service.ClipboardLanded(ctx, hold, "new"); ok || err != nil {
		t.Fatalf("an unreadable count after the write: %v, %v", ok, err)
	}
}
