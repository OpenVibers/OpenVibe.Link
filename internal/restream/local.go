package restream

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// settingsFile holds what only this machine's person sets, in Link's panel: the address switch and the last upload
// test. Nothing from the network writes it.
const settingsFile = "restream.json"

// snapshotFile is what a running restream writes every few seconds for the panel. It never holds a key or an address.
const snapshotFile = "restream-now.json"

// snapshotFresh: an older snapshot means nothing is sending any more.
const snapshotFresh = 15 * time.Second

// Settings are this machine's own. AllowPrivate is off until the person turns it on in the panel. Send is "Send my
// streams from this machine": while it is on, Link's service runs the own worker (docs/restream.md). It is off until
// the person turns it on here: the panel, `openvibe-link restream on` or install.sh --restream.
type Settings struct {
	AllowPrivate bool    `json:"allow_private"`
	Send         bool    `json:"send"`
	Upload       *Upload `json:"upload,omitempty"`
}

// LoadSettings reads them from Link's state folder. A missing or broken file is the default: everything off.
func LoadSettings(dir string) Settings {
	var s Settings
	if b, err := os.ReadFile(filepath.Join(dir, settingsFile)); err == nil && json.Unmarshal(b, &s) != nil {
		s = Settings{}
	}
	return s
}

// SaveSettings writes them for this machine's user only. A change of what is there goes through ChangeSettings.
func SaveSettings(dir string, s Settings) error { return writeJSON(dir, settingsFile, s) }

// SettingsLock is the lock file beside restream.json that every change of it holds.
const SettingsLock = settingsFile + ".lock"

// ChangeSettings reads the settings, changes them with f and writes them back, one change at a time across every
// process of this machine: `openvibe-link restream on|off` beside the panel's upload test or address switch never
// loses either change.
func ChangeSettings(dir string, f func(*Settings)) error {
	return ChangeSettingsIf(dir, func(s *Settings) error { f(s); return nil })
}

// ChangeSettingsIf is ChangeSettings for a change that may no longer stand once the lock is held (a stop latched
// while it waited): f runs under the lock, and when it returns an error nothing is written and that error returned.
func ChangeSettingsIf(dir string, f func(*Settings) error) error {
	unlock, err := Lock(filepath.Join(dir, SettingsLock))
	if err != nil {
		return err
	}
	defer unlock()
	s := LoadSettings(dir)
	if err := f(&s); err != nil {
		return err
	}
	return SaveSettings(dir, s)
}

// UploadTestLock is the lock file one upload test holds while it runs, whoever started it (the panel or
// `openvibe-link restream test`): a second one on this machine is refused, not run beside it.
const UploadTestLock = "restream-test.lock"

// The two sources, and the two ways keys are kept, as Snapshot says them.
const (
	SourceOpenVibe = "openvibe" // way A: the one feed from OpenVibe
	SourceHere     = "here"     // way B: the intake on this machine, for OBS
	KeysSealed     = "sealed"   // sealed to this machine for one run, only in memory
	KeysHere       = "here"     // only in Link's own store on this machine
)

// Snapshot is what the panel shows of a running restream.
type Snapshot struct {
	Source      string    `json:"source"`
	Keys        string    `json:"keys"`
	Places      []State   `json:"places"`
	UploadKbps  int       `json:"upload_kbps"`            // what goes out to the places now
	QualityKbps int       `json:"quality_kbps,omitempty"` // what one place carries now
	At          time.Time `json:"at"`
}

// Snapshot is what this sender does now. The meter turns the bytes sent into a rate between calls.
func (s *Sender) Snapshot(source, keys string, m *Meter, now time.Time) Snapshot {
	snap := Snapshot{Source: source, Keys: keys, Places: s.States(), UploadKbps: m.Kbps(s.sent.Load(), now), At: now.UTC()}
	live := 0
	for _, p := range snap.Places {
		if p.State == "live" {
			live++
		}
	}
	if live > 0 {
		snap.QualityKbps = snap.UploadKbps / live
	}
	return snap
}

// WriteSnapshot is for the running restream: call it every few seconds.
func WriteSnapshot(dir string, snap Snapshot) error { return writeJSON(dir, snapshotFile, snap) }

// ClearSnapshot is for a restream that ends: the panel stops showing it at once.
func ClearSnapshot(dir string) { _ = os.Remove(filepath.Join(dir, snapshotFile)) }

// ReadSnapshot is the running restream's last snapshot; false when there is none or it is old (nothing sends).
func ReadSnapshot(dir string, now time.Time) (Snapshot, bool) {
	var snap Snapshot
	b, err := os.ReadFile(filepath.Join(dir, snapshotFile))
	if err != nil || json.Unmarshal(b, &snap) != nil || now.Sub(snap.At) > snapshotFresh || snap.At.After(now.Add(time.Minute)) {
		return Snapshot{}, false
	}
	return snap, true
}

// Busy says whether a running restream sends to a place now (one not failed, refused or stopped): the upload test
// would take the upload it uses. One that runs with no place to send to leaves the upload free for the test.
func Busy(dir string, now time.Time) bool {
	snap, ok := ReadSnapshot(dir, now)
	for _, p := range snap.Places {
		if ok && p.State != "failed" && p.State != "refused" && p.State != "stopped" {
			return true
		}
	}
	return false
}

// Meter turns a growing byte count into kbit/s, over at least a second between readings.
type Meter struct {
	mu   sync.Mutex
	at   time.Time
	n    int64
	kbps int
}

func (m *Meter) Kbps(total int64, now time.Time) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.at.IsZero() || total < m.n {
		m.at, m.n = now, total
		return m.kbps
	}
	if d := now.Sub(m.at); d >= time.Second {
		m.kbps = int(float64(total-m.n) * 8 / d.Seconds() / 1000)
		m.at, m.n = now, total
	}
	return m.kbps
}

func writeJSON(dir, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}
