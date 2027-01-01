package restream

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Source is what this machine sends on: a feed from OpenRestream (way A) or the local intake (way B).
type Source struct {
	URL   string
	Input []string // ffmpeg flags before -i, set by Link's own code only
}

// Backoff holds the rules OpenRestream's output runner learned (workers/restream/output-runner.js).
type Backoff struct {
	Base, Max, RapidCrash, Stable, LiveAck time.Duration
	MaxRestarts, RapidGiveUp               int
}

// DefaultBackoff matches OpenRestream's defaults (server/config.js outputs).
var DefaultBackoff = Backoff{Base: 5 * time.Second, Max: 2 * time.Minute, RapidCrash: 5 * time.Second,
	Stable: 30 * time.Second, LiveAck: 20 * time.Second, MaxRestarts: 30, RapidGiveUp: 4}

// filled takes OpenRestream's default for every rule left at zero (or below): a LiveAck of 0 would end every attempt
// at once, a Base of 0 would retry without a pause, and a MaxRestarts or RapidGiveUp of 0 would give up at once.
func (b Backoff) filled() Backoff {
	d := DefaultBackoff
	for _, f := range []struct{ v, def *time.Duration }{{&b.Base, &d.Base}, {&b.Max, &d.Max}, {&b.RapidCrash, &d.RapidCrash}, {&b.Stable, &d.Stable}, {&b.LiveAck, &d.LiveAck}} {
		if *f.v <= 0 {
			*f.v = *f.def
		}
	}
	if b.MaxRestarts <= 0 {
		b.MaxRestarts = d.MaxRestarts
	}
	if b.RapidGiveUp <= 0 {
		b.RapidGiveUp = d.RapidGiveUp
	}
	b.Max = max(b.Max, b.Base)
	return b
}

// Options are this machine's: nothing in here comes from the network.
type Options struct {
	FFmpeg       string
	AllowPrivate bool // only from Link's own panel on this machine
	Backoff      Backoff
	Resolve      func(context.Context, string) ([]net.IPAddr, error)
	Dial         func(context.Context, string, string) (net.Conn, error)
	spawned      func(context.Context, []string) // tests: every ffmpeg about to start, with the context it runs under
}

// State is what the person sees for one place.
type State struct {
	Place     string    `json:"place"`
	State     string    `json:"state"` // starting, live, retrying, failed, refused, stopped
	Attempts  int       `json:"attempts"`
	LastError string    `json:"last_error,omitempty"`
	NextTry   time.Time `json:"next_try,omitzero"`
}

// Sender runs one source to many places; each place on its own, so one that fails never touches the others.
type Sender struct {
	opt    Options
	mu     sync.Mutex
	states []State
}

func New(opt Options) *Sender {
	if opt.FFmpeg == "" {
		opt.FFmpeg = "ffmpeg"
	}
	opt.Backoff = opt.Backoff.filled()
	if opt.Resolve == nil {
		opt.Resolve = net.DefaultResolver.LookupIPAddr
	}
	if opt.Dial == nil {
		opt.Dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	return &Sender{opt: opt}
}

// States is a copy of every place's state, in the person's order.
func (s *Sender) States() []State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]State(nil), s.states...)
}

// set changes one place of one run: a run that is still ending never writes into a newer run's places.
func (s *Sender) set(states []State, i int, f func(*State)) {
	s.mu.Lock()
	f(&states[i])
	s.mu.Unlock()
}

// Run sends until ctx ends. The source is read once and its picture passed on as it is to every place.
func (s *Sender) Run(ctx context.Context, src Source, places []Place) error {
	states := make([]State, len(places))
	for i, p := range places {
		states[i] = State{Place: p.ID, State: "starting"}
	}
	s.mu.Lock()
	s.states = states
	s.mu.Unlock()
	source := &hub{subs: map[chan []byte]bool{}}
	args := append(append([]string{"-hide_banner", "-loglevel", "warning"}, src.Input...), "-i", src.URL, "-map", "0:v:0", "-map", "0:a:0?", "-c", "copy", "-f", "mpegts", "pipe:1")
	// The source lives only as long as a place does: once every place has ended (by itself or with ctx), it is
	// stopped and waited for, so nothing of this run is left working after Run returns.
	sctx, stopSource := context.WithCancel(ctx)
	sourceDone := make(chan struct{})
	go func() { defer close(sourceDone); s.keep(sctx, args, source) }()
	var wg sync.WaitGroup
	for i, p := range places {
		wg.Add(1)
		go func() { defer wg.Done(); s.place(ctx, states, i, p, source) }()
	}
	wg.Wait()
	stopSource()
	<-sourceDone
	return ctx.Err()
}

// keep runs the source for the whole run, again after a pause if it ends.
func (s *Sender) keep(ctx context.Context, args []string, out *hub) {
	for delay := s.opt.Backoff.Base; ctx.Err() == nil; delay = min(delay*3/2, s.opt.Backoff.Max) {
		_ = s.ffmpeg(ctx, args, nil, func(r io.Reader) { out.pump(r) })
		sleep(ctx, delay)
	}
}

// place keeps one place going with growing pauses, and gives up by OpenRestream's rules.
func (s *Sender) place(ctx context.Context, states []State, i int, p Place, feed *hub) {
	var t target
	resolved := false
	b := s.opt.Backoff
	delay, attempts, rapid, everLive := b.Base, 0, 0, false
	for {
		s.set(states, i, func(st *State) { st.State, st.NextTry = "starting", time.Time{} })
		var ran, liveFor time.Duration
		var err error
		if !resolved {
			// The name is resolved once for the run, but a first answer that did not come is tried again like any
			// failed attempt; a place that is refused or malformed stays so.
			if t, err = s.check(ctx, p); err == nil {
				resolved = true
			} else if ctx.Err() == nil && err != errUnresolved {
				s.set(states, i, func(st *State) {
					st.State, st.LastError = map[bool]string{true: "refused", false: "failed"}[err == errRefused], err.Error()
				})
				return
			}
		}
		if resolved {
			ran, liveFor, err = s.once(ctx, states, i, t, p.Key, feed)
		}
		if ctx.Err() != nil {
			s.set(states, i, func(st *State) { st.State = "stopped" })
			return
		}
		everLive = everLive || liveFor > 0
		if liveFor >= b.Stable {
			delay, attempts, rapid = b.Base, 0, 0
		}
		if liveFor == 0 && ran < b.RapidCrash {
			rapid, delay = rapid+1, min(delay*2, b.Max)
		} else {
			rapid = 0
		}
		msg := err.Error()
		if attempts >= b.MaxRestarts || (rapid >= b.RapidGiveUp && !everLive) {
			s.set(states, i, func(st *State) { st.State, st.LastError = "failed", msg+" (gave up)" })
			return
		}
		wait := delay
		delay, attempts = min(delay*3/2, b.Max), attempts+1
		s.set(states, i, func(st *State) {
			st.State, st.Attempts, st.LastError, st.NextTry = "retrying", attempts, msg, time.Now().Add(wait)
		})
		if !sleep(ctx, wait) {
			s.set(states, i, func(st *State) { st.State = "stopped" })
			return
		}
	}
}

// once is one ffmpeg for one place: it reads the feed from its stdin and publishes to the relay, never with the key.
func (s *Sender) once(ctx context.Context, states []State, i int, t target, key string, feed *hub) (ran, liveFor time.Duration, err error) {
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ph := placeholder(len(key))
	port, relayErr, err := s.relay(pctx, t, ph, []byte(key))
	if err != nil {
		return 0, 0, err
	}
	args := []string{"-hide_banner", "-loglevel", "warning", "-progress", "pipe:1", "-stats_period", "1",
		"-analyzeduration", "1000000", "-f", "mpegts", "-i", "pipe:0", "-map", "0", "-c", "copy", "-muxdelay", "0", "-muxpreload", "0", "-flush_packets", "1",
		"-max_muxing_queue_size", "4096", "-rtmp_live", "live", "-rtmp_app", t.app, "-rtmp_playpath", string(ph),
		"-rtmp_tcurl", t.tcURL, "-f", "flv", "-flvflags", "no_duration_filesize", "rtmp://127.0.0.1:" + itoa(port) + "/" + t.app}
	start := time.Now()
	var liveAt time.Time
	var unanswered atomic.Bool
	ack := time.AfterFunc(s.opt.Backoff.LiveAck, func() { unanswered.Store(true); cancel() })
	defer ack.Stop()
	err = s.ffmpeg(pctx, args, feed, func(r io.Reader) {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			k, v, _ := strings.Cut(sc.Text(), "=")
			if liveAt.IsZero() && (k == "frame" || k == "out_time_us") && v != "0" && v != "N/A" {
				liveAt = time.Now()
				ack.Stop()
				s.set(states, i, func(st *State) { st.State, st.LastError = "live", "" })
			}
		}
	})
	if !liveAt.IsZero() {
		liveFor = time.Since(liveAt)
	}
	cancel() // a relay that ffmpeg never reached stops waiting
	if rerr := <-relayErr; rerr != nil {
		err = rerr
	} else if liveAt.IsZero() && unanswered.Load() {
		err = errors.New("no answer from the place within " + s.opt.Backoff.LiveAck.String())
	}
	if err == nil {
		err = errors.New("the place closed the stream")
	}
	return time.Since(start), liveFor, err
}

// ffmpeg runs one process: in (if any) feeds its stdin, read gets its stdout. The error is short and plain.
func (s *Sender) ffmpeg(ctx context.Context, args []string, in *hub, read func(io.Reader)) error {
	if s.opt.spawned != nil {
		s.opt.spawned(ctx, args)
	}
	cmd := exec.CommandContext(ctx, s.opt.FFmpeg, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	var tail lastLines
	cmd.Stderr = &tail
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stdin io.WriteCloser
	if in != nil {
		if stdin, err = cmd.StdinPipe(); err != nil {
			return err
		}
	}
	if err := cmd.Start(); err != nil {
		return errors.New("ffmpeg did not start: " + err.Error())
	}
	if in != nil {
		ch := in.join()
		defer in.leave(ch)
		go func() {
			defer stdin.Close()
			for b := range ch {
				if _, err := stdin.Write(b); err != nil {
					return
				}
			}
		}()
	}
	read(out)
	if err := cmd.Wait(); err != nil {
		return friendly(tail.String(), err)
	}
	return nil
}

func friendly(stderr string, err error) error {
	t := strings.ToLower(stderr)
	if strings.Contains(t, "badname") || strings.Contains(t, "unauthorized") || strings.Contains(t, "rejected") {
		return errors.New("the place refused the key")
	}
	if line := strings.TrimSpace(stderr); line != "" {
		line = line[strings.LastIndex(line, "\n")+1:]
		return errors.New(line[:min(len(line), 160)])
	}
	return errors.New("ffmpeg stopped: " + err.Error())
}

// lastLines keeps the end of ffmpeg's stderr (which never holds a key: ffmpeg never has one). Read it after Wait.
type lastLines struct{ b []byte }

func (l *lastLines) Write(p []byte) (int, error) {
	l.b = append(l.b, p...)[max(0, len(l.b)+len(p)-2048):]
	return len(p), nil
}
func (l *lastLines) String() string { return string(l.b) }

// hub hands every chunk of a feed to each reader. A reader that falls behind is dropped (its place starts again);
// it never slows the feed or the other places.
type hub struct {
	mu   sync.Mutex
	subs map[chan []byte]bool
}

func (h *hub) join() chan []byte {
	c := make(chan []byte, 256)
	h.mu.Lock()
	h.subs[c] = true
	h.mu.Unlock()
	return c
}

func (h *hub) leave(c chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs[c] {
		delete(h.subs, c)
		close(c)
	}
}

func (h *hub) pump(r io.Reader) {
	for {
		buf := make([]byte, 32<<10)
		n, err := r.Read(buf)
		if n > 0 {
			h.mu.Lock()
			for c := range h.subs {
				select {
				case c <- buf[:n]:
				default:
					delete(h.subs, c)
					close(c)
				}
			}
			h.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
