package restream

import (
	"context"
	"errors"
	"io"
	"math"
	"strconv"
	"sync/atomic"
	"time"
)

// Limits are what this machine may send (docs/restream.md, "Limits"). Zero is no limit.
type Limits struct {
	UploadKbps int     `json:"upload_kbps,omitempty"`
	DayGB      float64 `json:"day_gb,omitempty"`
	MonthGB    float64 `json:"month_gb,omitempty"`
	Places     int     `json:"places,omitempty"`
}

// Valid refuses what nobody means: a negative number, or more than 100 Gbit/s, 1 PB or 10000 places.
func (l Limits) Valid() error {
	if l.UploadKbps < 0 || l.UploadKbps > 100_000_000 || l.Places < 0 || l.Places > 10000 ||
		!(l.DayGB >= 0 && l.DayGB <= 1e6) || !(l.MonthGB >= 0 && l.MonthGB <= 1e6) {
		return errors.New("a limit is out of range")
	}
	return nil
}

// pick is the stricter of this machine's limit and the web's, and who set it. No limit (0) loses to any limit, so
// the web can lower a limit set here but never raise it: that is done here only.
func pick[T int | float64](here, web T) (T, string) {
	if web > 0 && (here == 0 || web < here) {
		return web, "set on the web"
	}
	return here, "set on this machine"
}

// Stricter is the limit that holds, field by field.
func Stricter(here, web Limits) Limits {
	var l Limits
	l.UploadKbps, _ = pick(here.UploadKbps, web.UploadKbps)
	l.DayGB, _ = pick(here.DayGB, web.DayGB)
	l.MonthGB, _ = pick(here.MonthGB, web.MonthGB)
	l.Places, _ = pick(here.Places, web.Places)
	return l
}

// SetLimits changes the limits; the sender holds them within one tick (1 s). here comes only from Link's own panel or
// config on this machine, web from the machine's owner on OpenVibe (for official machines, the staff who own them).
func (s *Sender) SetLimits(here, web Limits) error {
	if here.Valid() != nil || web.Valid() != nil {
		return errors.New("a limit is out of range")
	}
	s.mu.Lock()
	s.here, s.web = here, web
	s.mu.Unlock()
	return nil
}

// why says why the place at rank (its place in the person's order among those that can run) waits, or "". Each
// place gets the picture as it comes in, so each uses what comes in: the last places wait, never the first.
func why(here, web Limits, rank, inKbps int, day, month int64, counted bool) string {
	for _, c := range []struct {
		here, web float64
		used      int64
		when      string
	}{{here.MonthGB, web.MonthGB, month, "this month's "}, {here.DayGB, web.DayGB, day, "today's "}} {
		if v, by := pick(c.here, c.web); v > 0 && !counted {
			return "waits: this machine's traffic is not counted, so " + c.when + "limit cannot be held"
		} else if v > 0 && c.used+reserveChunk > gbCap(v) { // the last reservation would not fit: the same test as metered
			return "waits: " + c.when + strconv.FormatFloat(v, 'f', -1, 64) + " GB are used (" + by + ")"
		}
	}
	if v, by := pick(here.Places, web.Places); v > 0 && rank >= v {
		return "waits: at most " + strconv.Itoa(v) + map[bool]string{true: " place (", false: " places ("}[v == 1] + by + ")"
	}
	if v, by := pick(here.UploadKbps, web.UploadKbps); v > 0 {
		if inKbps <= 0 {
			return "waits: measuring the stream first"
		}
		limit := "the upload limit of " + strconv.FormatFloat(float64(v)/1000, 'f', -1, 64) + " Mbit/s (" + by + ")"
		if rank == 0 && inKbps > v {
			return "waits: the stream (" + strconv.FormatFloat(float64(inKbps)/1000, 'f', 1, 64) + " Mbit/s) is more than " + limit
		}
		if (rank+1)*inKbps > v {
			return "waits: the places before it use " + limit
		}
	}
	return ""
}

// whyLocked is why for place i now. Places that failed or were refused send nothing and take no room.
func (s *Sender) whyLocked(at slot, day, month int64) string {
	rank := 0
	for _, st := range at.r.states[:at.i] {
		if st.State != "failed" && st.State != "refused" {
			rank++
		}
	}
	return why(s.here, s.web, rank, s.inKbps, day, month, s.opt.Budget != nil)
}

func (s *Sender) usage() (day, month int64) {
	if s.opt.Budget == nil {
		return 0, 0
	}
	return s.opt.Budget.Usage()
}

// waitTurn holds place i while a limit says so. A place that waited starts again one at a time, one a tick.
func (s *Sender) waitTurn(ctx context.Context, at slot) bool {
	waited := false
	for {
		day, month := s.usage()
		s.mu.Lock()
		w := s.whyLocked(at, day, month)
		if w == "" && (!waited || time.Since(s.woke) >= s.opt.tick) {
			if waited {
				s.woke = time.Now()
			}
			s.mu.Unlock()
			return true
		}
		if w != "" {
			st := &at.r.states[at.i]
			st.State, st.Waits, st.NextTry, waited = "waiting", w, time.Time{}, true
		}
		s.mu.Unlock()
		if !sleep(ctx, s.opt.tick) {
			return false
		}
	}
}

// watch measures once a tick and stops a running place that no longer fits, so a lower limit holds within 2 s.
func (s *Sender) watch(ctx context.Context, r *run) {
	last := time.Now()
	for sleep(ctx, s.opt.tick) {
		now := time.Now()
		day, month := s.usage()
		s.mu.Lock()
		if k := s.in.tick(now.Sub(last)); k > 0 {
			s.inKbps = k // a source that stalls keeps its last rate: its places are not all stopped for it
		}
		for i := range r.states {
			r.states[i].OutKbps = r.out[i].tick(now.Sub(last))
			if r.running[i] != nil && s.whyLocked(slot{r, i}, day, month) != "" {
				r.running[i]()
			}
		}
		s.mu.Unlock()
		last = now
	}
}

// meter is bytes over the last five ticks. n is added without a lock; tick is called under the sender's.
type meter struct {
	n     atomic.Int64
	bytes [5]int64
	ms    [5]int64
	k     int
}

func (m *meter) tick(d time.Duration) int {
	m.bytes[m.k%5], m.ms[m.k%5] = m.n.Swap(0), max(d.Milliseconds(), 1)
	m.k++
	var b, ms int64
	for j := range m.bytes {
		b, ms = b+m.bytes[j], ms+m.ms[j]
	}
	return int(b * 8 / ms) // bits per millisecond = kbit/s
}

type counted struct {
	r io.Reader
	m *meter
}

func (c counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.m.n.Add(int64(n))
	return n, err
}

// metered counts what goes out to place i, reserving it in the Link's one Budget before it is sent.
type metered struct {
	w      io.Writer
	s      *Sender
	out    *meter // place i's, taken under the sender's lock: the own worker appends places while others send
	credit int64
}

func (s *Sender) metered(w io.Writer, at slot) *metered {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &metered{w: w, s: s, out: at.r.out[at.i]}
}

func (m *metered) Write(p []byte) (int, error) {
	if b := m.s.opt.Budget; b != nil && m.credit < int64(len(p)) {
		m.s.mu.Lock()
		l := Stricter(m.s.here, m.s.web)
		m.s.mu.Unlock()
		chunk := max(reserveChunk, int64(len(p)))
		if err := b.ReserveDay(chunk, gbCap(l.DayGB), gbCap(l.MonthGB)); err != nil {
			return 0, err
		}
		m.credit += chunk
	}
	n, err := m.w.Write(p)
	m.credit -= int64(n)
	m.out.n.Add(int64(n))
	m.s.sent.Add(int64(n))
	return n, err
}

// reserveChunk is reserved at a time: a crash overcounts at most this much for each place, never undercounts.
const reserveChunk = 1 << 20

func gbCap(gb float64) int64 {
	if gb <= 0 {
		return math.MaxInt64
	}
	return int64(gb * 1e9)
}

// Flow is what the picture needs: the stream in, each place out and what waits and why, the limit that holds and
// what today and this month used.
type Flow struct {
	InKbps     int     `json:"in_kbps"`
	OutKbps    int     `json:"out_kbps"`
	Limits     Limits  `json:"limits"`
	DayBytes   int64   `json:"day_bytes"`
	MonthBytes int64   `json:"month_bytes"`
	Places     []State `json:"places"`
}

func (s *Sender) Flow() Flow {
	day, month := s.usage()
	s.mu.Lock()
	defer s.mu.Unlock()
	f := Flow{InKbps: s.inKbps, Limits: Stricter(s.here, s.web), DayBytes: day, MonthBytes: month, Places: append([]State(nil), s.r.states...)}
	for _, st := range f.Places {
		f.OutKbps += st.OutKbps
	}
	return f
}

// Report sends the Flow once a second while somebody looks at the picture, else every 10 s.
func (s *Sender) Report(ctx context.Context, looking func() bool, send func(Flow)) {
	s.report(ctx, looking, send, time.Second, 10*time.Second)
}

func (s *Sender) report(ctx context.Context, looking func() bool, send func(Flow), fast, slow time.Duration) {
	var last time.Time
	for {
		if looking() || time.Since(last) >= slow {
			send(s.Flow())
			last = time.Now()
		}
		if !sleep(ctx, fast) {
			return
		}
	}
}
