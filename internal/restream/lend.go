package restream

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Lend is this machine's yes to carry somebody else's restreams (docs/restream.md, "Lend this machine"). It is made
// and ended only in Link's own panel on this machine and kept in <config>/restream-lends.json. Nothing from the
// network writes it: OpenVibe is told it, and a lend OpenVibe names that is not here carries nothing.
type Lend struct {
	To         string    `json:"to"`                    // the OpenVibe name of the one who borrows, as the lender typed it
	Places     int       `json:"places"`                // at most this many of their places at once
	UploadKbps int       `json:"upload_kbps,omitempty"` // what their places may send together; 0 is no limit of its own
	Hours      string    `json:"hours,omitempty"`       // "18:00-23:00" on this machine's clock, may pass midnight; "" is any hour
	Until      time.Time `json:"until,omitzero"`        // it ends by itself then; zero: when the lender ends it
	Since      time.Time `json:"since"`
}

// LendsFile is where the lends of this machine are kept, in its config directory.
const LendsFile = "restream-lends.json"

var lendName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{1,31}$`)

// LendName is a name as it is compared: "@Sam" and "sam" are the same person.
func LendName(s string) string { return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "@")) }

// Valid says what is wrong with a lend, in words for the lender.
func (l Lend) Valid() error {
	switch {
	case !lendName.MatchString(l.To):
		return errors.New("name the one who borrows by their OpenVibe name: 2 to 32 letters, digits, dots, dashes or underscores")
	case l.Places < 1 || l.Places > 100:
		return errors.New("lend 1 to 100 places")
	case l.UploadKbps < 0 || l.UploadKbps > 10_000_000:
		return errors.New("the upload is 0 (no limit of its own) to 10,000 Mbit/s")
	}
	if _, _, err := lendHours(l.Hours); err != nil {
		return err
	}
	return nil
}

func lendHours(h string) (from, to int, err error) {
	if h == "" {
		return 0, 0, nil
	}
	var fh, fm, th, tm int
	if n, _ := fmt.Sscanf(h, "%d:%d-%d:%d", &fh, &fm, &th, &tm); n != 4 || fh > 23 || th > 23 || fm > 59 || tm > 59 ||
		fh < 0 || th < 0 || fm < 0 || tm < 0 || fh*60+fm == th*60+tm || h != fmt.Sprintf("%02d:%02d-%02d:%02d", fh, fm, th, tm) {
		return 0, 0, errors.New(`the hours are like "18:00-23:00", or empty for any hour`)
	}
	return fh*60 + fm, th*60 + tm, nil
}

// Open says whether the lend carries anything now, and if not, why, in words for both of them.
func (l Lend) Open(now time.Time) (bool, string) {
	if !l.Until.IsZero() && !now.Before(l.Until) {
		return false, "the lend ended"
	}
	from, to, err := lendHours(l.Hours)
	if err != nil {
		return false, err.Error()
	}
	if m := now.Hour()*60 + now.Minute(); l.Hours != "" && !(from < to && m >= from && m < to) && !(from > to && (m >= from || m < to)) {
		return false, "outside the hours it is lent (" + l.Hours + ")"
	}
	return true, ""
}

// LoadLends reads this machine's lends. No file is no lend.
func LoadLends(dir string) ([]Lend, error) {
	b, err := os.ReadFile(filepath.Join(dir, LendsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var f struct {
		Lends []Lend `json:"lends"`
	}
	if err != nil || json.Unmarshal(b, &f) != nil {
		return nil, fmt.Errorf("%s could not be read", filepath.Join(dir, LendsFile))
	}
	return f.Lends, nil
}

// lendsMu makes each change to the lends file one read and one write: the panel answers requests at once, and
// without it End now beside another save could write the ended lend back, or two saves could lose one.
var lendsMu sync.Mutex

// SaveLend keeps a lend, in place of one to the same person. Only Link's own panel on this machine calls it.
func SaveLend(dir string, l Lend, now time.Time) error {
	l.To = LendName(l.To)
	if err := l.Valid(); err != nil {
		return err
	}
	if !l.Until.IsZero() && !l.Until.After(now) {
		return errors.New("the end is already past")
	}
	lendsMu.Lock()
	defer lendsMu.Unlock()
	lends, err := LoadLends(dir)
	if err != nil {
		return err
	}
	l.Since = now.UTC()
	lends = append(slices.DeleteFunc(lends, func(o Lend) bool { return o.To == l.To }), l)
	return writeLends(dir, lends)
}

// EndLend ends the lend to one person at once: `restream start` stops their places within one report.
func EndLend(dir, to string) error {
	lendsMu.Lock()
	defer lendsMu.Unlock()
	lends, err := LoadLends(dir)
	if err != nil {
		return err
	}
	to = LendName(to)
	kept := slices.DeleteFunc(lends, func(o Lend) bool { return o.To == to })
	if len(kept) == len(lends) {
		return fmt.Errorf("this machine is not lent to %s", to)
	}
	return writeLends(dir, kept)
}

// writeLends writes the file whole, mode 0600: another user of this machine can neither read nor add a lend.
func writeLends(dir string, lends []Lend) error {
	b, _ := json.MarshalIndent(map[string]any{"version": 1, "lends": append([]Lend{}, lends...)}, "", "  ")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".lends-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, LendsFile))
}

// lendsSaid is what OpenRestream is told of this machine's lends, so it gives this machine the places of those people
// only, and only while a lend is open. Told is not trusted: lent() checks every output against the file here. nil is
// a run without lends (nothing is said).
func (w *ownWorker) lendsSaid() []map[string]any {
	if w.opt.Lends == nil {
		return nil
	}
	out := []map[string]any{}
	for _, l := range w.opt.Lends() {
		open, why := l.Open(time.Now())
		out = append(out, map[string]any{"to": l.To, "places": l.Places, "upload_kbps": l.UploadKbps, "hours": l.Hours,
			"until": l.Until, "open": open, "why": why})
	}
	return out
}

// lent decides, for one heartbeat, which of the borrowers' outputs may not run here now, and why. Their places go in
// the heartbeat's order: the first that fit in the lend's places and upload run, the rest wait. The machine's own
// person's outputs are never counted against a lend. A borrower's key is always sealed to this run (place): way A has
// no place whose key is kept here, so a lent machine never keeps one.
func (w *ownWorker) lent(outs []heartOut) map[string]OutputState {
	var lends []Lend
	if w.opt.Lends != nil {
		lends = w.opt.Lends()
	}
	now, no := time.Now(), map[string]OutputState{}
	w.mu.Lock()
	for id, h := range w.outs {
		if h.at.r == nil { // not given to the sender yet: nothing it sent to measure
			continue
		}
		st := w.s.state(h.at)
		if k := max(st.Kbps, float64(st.OutKbps)); k > 0 {
			w.used[id] = k
		}
	}
	w.mu.Unlock()
	listed := map[string]bool{}
	for _, o := range outs {
		listed[o.ID] = true
	}
	for id := range w.used { // kept while OpenRestream still names it, so one given back never restarts into the limit
		if !listed[id] {
			delete(w.used, id)
		}
	}
	byWho, order := map[string][]heartOut{}, []string{}
	for _, o := range outs {
		if o.For == "" || !w.wanted(o) {
			continue
		}
		who := LendName(o.For)
		if _, ok := byWho[who]; !ok {
			order = append(order, who)
		}
		byWho[who] = append(byWho[who], o)
	}
	for _, who := range order {
		say := func(o heartOut, state, why string) {
			name := o.Destination.Name
			if name == "" {
				name = o.ID
			}
			no[o.ID] = OutputState{OutputID: o.ID, Epoch: o.Epoch, Name: name, For: who, State: state, LastError: why, Waits: map[bool]string{true: why}[state == "waiting"]}
		}
		i := slices.IndexFunc(lends, func(l Lend) bool { return l.To == who })
		open, why := false, "this machine is not lent to "+who
		if i >= 0 {
			open, why = lends[i].Open(now)
		}
		// unmeasured: a place that goes without a measure of its own is let go only one at a time under an upload
		// limit, so places that have not sent yet never start together past what was lent.
		n, sum, unmeasured := 0, 0.0, false
		for _, o := range byWho[who] {
			used := w.used[o.ID]
			switch {
			case !open:
				say(o, "refused", why)
			case n >= lends[i].Places:
				say(o, "waiting", fmt.Sprintf("waits: this machine is lent for %d places at once", lends[i].Places))
			case lends[i].UploadKbps > 0 && (sum+used > float64(lends[i].UploadKbps) ||
				used == 0 && (unmeasured || sum >= float64(lends[i].UploadKbps))):
				say(o, "waiting", fmt.Sprintf("waits: the places before it use the lent upload of %g Mbit/s", float64(lends[i].UploadKbps)/1000))
			default:
				n, sum, unmeasured = n+1, sum+used, unmeasured || used == 0
			}
		}
	}
	return no
}

// holdLends stops each running output that may not run here any more, against the last outputs OpenRestream named,
// and reports why (refused goes to OpenRestream as failed, waiting as error, with the reason), so the borrower's
// stream can go out another way instead; it never waits on a lend that ended, even while OpenRestream does not answer.
func (w *ownWorker) holdLends() {
	for id, st := range w.lent(w.known) {
		w.mu.Lock()
		h := w.outs[id]
		w.mu.Unlock()
		if h == nil || h.epoch != st.Epoch {
			continue
		}
		w.stop(id)
		w.setProblem(id, st)
	}
}
