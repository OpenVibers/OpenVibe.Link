package restream

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/egress"
)

// Source is what this machine sends on: a feed from OpenRestream (way A) or the local intake (way B).
type Source struct {
	URL   string
	Input []string // ffmpeg flags before -i, set by Link's own code only
	// Open, when set, is the feed pulled by Link itself (with its credential in a header ffmpeg never sees): each
	// start of the source ffmpeg opens it again and reads it as FLV on stdin. URL is then only its name.
	Open func(context.Context) (io.ReadCloser, error)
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
	// AllowPrivateNow is the panel's switch as it stands: asked for each place, and every second while one inside a
	// network is sent to, so turning it off ends that place at once.
	AllowPrivateNow func() bool
	Backoff         Backoff
	Resolve         func(context.Context, string) ([]net.IPAddr, error)
	Dial            func(context.Context, string, string) (net.Conn, error)
	Encoder         string                          // "vaapi" when `desk check` reports it, else libx264 (encode.go)
	Threads         int                             // libx264's threads for each extra encode; 0 is 2, as OpenRestream's
	Budget          *egress.Budget                  // egress.NewBudget of the Link's usage file, the one egress.Serve counts in: day and month
	spawned         func(context.Context, []string) // tests: every ffmpeg about to start, with the context it runs under
	tick            time.Duration                   // tests; 1 s
}

// State is what the person sees for one place.
type State struct {
	Place     string    `json:"place"`
	State     string    `json:"state"` // starting, live, retrying, waiting (a limit), failed, refused, stopped
	Attempts  int       `json:"attempts"`
	LastError string    `json:"last_error,omitempty"`
	NextTry   time.Time `json:"next_try,omitzero"`
	Waits     string    `json:"waits,omitempty"` // why it waits, in plain words
	OutKbps   int       `json:"out_kbps"`        // what it sent over the last 5 s
	// What ffmpeg's -progress says about this attempt: frames, time sent and bitrate.
	Frame int64   `json:"frame,omitempty"`
	FPS   float64 `json:"fps,omitempty"`
	OutMS int64   `json:"out_ms,omitempty"`
	Kbps  float64 `json:"bitrate_kbps,omitempty"`
}

// Sender runs one source to many places; each place on its own, so one that fails never touches the others.
type Sender struct {
	opt       Options
	mu        sync.Mutex
	states    []State
	here, web Limits
	in        meter
	inKbps    int
	out       []*meter
	running   []context.CancelFunc // the attempt each place runs now
	woke      time.Time
	sent      atomic.Int64   // bytes sent to the places, all of them: the upload in use, before each platform's framing
	procs     sync.WaitGroup // the source, encode and place loops the own worker started: it waits for their ffmpegs
}

func New(opt Options) *Sender {
	if opt.FFmpeg == "" {
		opt.FFmpeg = "ffmpeg"
	}
	opt.Backoff = opt.Backoff.filled()
	if opt.Resolve == nil {
		opt.Resolve = net.DefaultResolver.LookupIPAddr
	}
	if opt.tick <= 0 {
		opt.tick = time.Second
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

func (s *Sender) set(i int, f func(*State)) { s.mu.Lock(); f(&s.states[i]); s.mu.Unlock() }

// Run sends until ctx ends. The source is read once and its picture passed on as it is to every place.
func (s *Sender) Run(ctx context.Context, src Source, places []Place) error {
	states := make([]State, len(places))
	for i, p := range places {
		states[i] = State{Place: p.ID, State: "starting"}
	}
	s.mu.Lock()
	s.states, s.out, s.running = states, make([]*meter, len(places)), make([]context.CancelFunc, len(places))
	for i := range s.out {
		s.out[i] = &meter{}
	}
	s.mu.Unlock()
	// The source (and every encode of it) lives only as long as a place does: once every place has ended (by itself
	// or with ctx), it is stopped and waited for, so nothing of this run is left working after Run returns.
	sctx, stopSource := context.WithCancel(ctx)
	source := s.feeds(sctx, src)
	watched := make(chan struct{})
	go func() { defer close(watched); s.watch(sctx) }()
	var wg sync.WaitGroup
	for i, p := range places {
		wg.Add(1)
		go func() { defer wg.Done(); s.place(ctx, i, p, source) }()
	}
	wg.Wait()
	stopSource()
	source.wait()
	<-watched
	return ctx.Err()
}

// add is a place that joins a send already running (the own worker): the index of its state.
func (s *Sender) add(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states = append(s.states, State{Place: id, State: "starting"})
	s.out, s.running = append(s.out, &meter{}), append(s.running, nil)
	return len(s.states) - 1
}

// keep runs the source (or one encode, reading in) for as long as ctx, again after a pause if it ends. open, when
// set, is a pulled feed: opened again for each start, and ffmpeg's stdin.
func (s *Sender) keep(ctx context.Context, args []string, open func(context.Context) (io.ReadCloser, error), in, out *hub) {
	for delay := s.opt.Backoff.Base; ctx.Err() == nil; delay = min(delay*3/2, s.opt.Backoff.Max) {
		var body io.ReadCloser
		if open != nil {
			var err error
			if body, err = open(ctx); err != nil {
				sleep(ctx, delay)
				continue
			}
		}
		_ = s.ffmpeg(ctx, args, in, body, func(r io.Reader) {
			if in == nil { // the source: what comes in is counted once
				r = counted{r, &s.in}
			}
			out.pump(r)
		})
		if body != nil {
			body.Close()
		}
		sleep(ctx, delay)
	}
}

// place keeps one place going with growing pauses, and gives up by OpenRestream's rules.
func (s *Sender) place(ctx context.Context, i int, p Place, f *feeds) {
	var t target
	var feed *hub
	resolved := false
	b := s.opt.Backoff
	delay, attempts, rapid, everLive := b.Base, 0, 0, false
	for {
		var ran, liveFor time.Duration
		var err error
		if !resolved {
			// The name is resolved once for the run, but a first answer that did not come is tried again like any
			// failed attempt; a place that is refused or malformed stays so.
			if t, err = s.check(ctx, p); err == nil {
				resolved = true
				var end func()
				ctx, end = s.guardPrivate(ctx, i, t)
				defer end()
				var release func()
				feed, release = f.take(p.Need) // its encode starts only once the place can be sent to
				defer release()
			} else if ctx.Err() == nil && err != errUnresolved {
				s.set(i, func(st *State) {
					st.State, st.LastError = map[bool]string{true: "refused", false: "failed"}[err == errRefused], err.Error()
				})
				return
			}
		}
		if resolved {
			if !s.waitTurn(ctx, i) {
				s.set(i, func(st *State) { st.State = "stopped" })
				return
			}
			s.set(i, func(st *State) {
				st.State, st.NextTry, st.Waits, st.Frame, st.FPS, st.OutMS, st.Kbps = "starting", time.Time{}, "", 0, 0, 0, 0
			})
			ran, liveFor, err = s.once(ctx, i, t, p, feed)
		}
		if ctx.Err() != nil {
			s.set(i, func(st *State) { st.State = "stopped" })
			return
		}
		day, month := s.usage()
		s.mu.Lock()
		held := resolved && s.whyLocked(i, day, month) != ""
		s.mu.Unlock()
		if held { // a limit stopped it: that is not a failure, and it waits for its turn
			continue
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
			s.set(i, func(st *State) { st.State, st.LastError = "failed", msg+" (gave up)" })
			return
		}
		wait := delay
		delay, attempts = min(delay*3/2, b.Max), attempts+1
		s.set(i, func(st *State) {
			st.State, st.Attempts, st.LastError, st.NextTry = "retrying", attempts, msg, time.Now().Add(wait)
		})
		if !sleep(ctx, wait) {
			s.set(i, func(st *State) { st.State = "stopped" })
			return
		}
	}
}

// guardPrivate watches a place inside a network: the panel's switch is asked every second while it is sent to, and
// turning it off ends the place at once, as refused. end stops the watch and says so.
func (s *Sender) guardPrivate(ctx context.Context, i int, t target) (context.Context, func()) {
	a, err := netip.ParseAddrPort(t.addr)
	if err != nil || egress.Public(a.Addr()) {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	var off atomic.Bool
	go func() {
		for sleep(ctx, time.Second) {
			if !s.private() {
				off.Store(true)
				cancel()
			}
		}
	}()
	return ctx, func() {
		cancel()
		if off.Load() {
			s.set(i, func(st *State) { st.State, st.LastError = "refused", errRefused.Error() })
		}
	}
}

// once is one ffmpeg for one place: it reads the feed from its stdin and publishes to the relay, never with the key.
func (s *Sender) once(ctx context.Context, i int, t target, p Place, feed *hub) (ran, liveFor time.Duration, err error) {
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.set(i, func(*State) { s.running[i] = cancel })
	defer s.set(i, func(*State) { s.running[i] = nil })
	args := []string{"-hide_banner", "-loglevel", "warning", "-progress", "pipe:1", "-stats_period", "1",
		"-analyzeduration", "1000000", "-f", "mpegts", "-i", "pipe:0", "-map", "0", "-c", "copy", "-muxdelay", "0", "-muxpreload", "0", "-flush_packets", "1",
		"-max_muxing_queue_size", "4096"}
	var port int
	var relayErr <-chan error
	if t.srt {
		sw := &srtSwap{sid: []byte(p.Key), pass: p.Passphrase}
		if p.Passphrase != "" {
			sw.phPass = string(placeholder(32))
		}
		sid := string(placeholder(16))
		if port, relayErr, err = s.srtRelay(pctx, i, t, sw); err != nil {
			return 0, 0, err
		}
		args = append(args, srtArgs(port, p, sid, sw.phPass)...)
	} else {
		ph := placeholder(len(p.Key))
		if port, relayErr, err = s.relay(pctx, i, t, ph, []byte(p.Key)); err != nil {
			return 0, 0, err
		}
		args = append(args, "-rtmp_live", "live", "-rtmp_app", t.app, "-rtmp_playpath", string(ph),
			"-rtmp_tcurl", t.tcURL, "-f", "flv", "-flvflags", "no_duration_filesize", "rtmp://127.0.0.1:"+itoa(port)+"/"+t.app)
	}
	start := time.Now()
	var liveAt time.Time
	var unanswered atomic.Bool
	ack := time.AfterFunc(s.opt.Backoff.LiveAck, func() { unanswered.Store(true); cancel() })
	defer ack.Stop()
	err = s.ffmpeg(pctx, args, feed, nil, func(r io.Reader) {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			k, v, _ := strings.Cut(sc.Text(), "=")
			progress(s, i, k, v)
			if liveAt.IsZero() && (k == "frame" || k == "out_time_us") && v != "0" && v != "N/A" {
				liveAt = time.Now()
				ack.Stop()
				s.set(i, func(st *State) { st.State, st.LastError = "live", "" })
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

// ffmpeg runs one process: in or body (if any) feeds its stdin, read gets its stdout. The error is short and plain.
func (s *Sender) ffmpeg(ctx context.Context, args []string, in *hub, body io.Reader, read func(io.Reader)) error {
	if s.opt.spawned != nil {
		s.opt.spawned(ctx, args)
	}
	cmd := exec.CommandContext(ctx, s.opt.FFmpeg, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	var tail lastLines
	cmd.Stderr = &tail
	if body != nil {
		cmd.Stdin = body
	}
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
