package restream

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// OwnOptions are what way A needs from this machine (docs/restream.md, "Way A"). Nothing here comes from the network.
type OwnOptions struct {
	Base    string                                // OpenRestream's origin: https://openre.stream
	Token   func(context.Context) (string, error) // this Link's node token (audience openvibe.openre), for the header only
	Name    string                                // this machine's name in the person's list; never a key
	Version string
	Sender  Options
	HTTP    *http.Client
	// Status gets every output's state after each heartbeat and every five seconds, for `restream status`, and the sender for the panel's
	// snapshot. It never holds a key.
	Status func([]OutputState, *Sender)
	// Lends is this machine's yes to carry others' places (lend.go), read again at every heartbeat: a lend ended in the
	// panel stops that person's places within one heartbeat. nil lends nothing.
	Lends func() []Lend
	// Fits, if set, is how many places this machine carries by the person's own upload test, or false before one. Each
	// heartbeat says it (`fits`, 0 to 1000), so OpenRestream can show it; the test itself runs only when the person asks.
	Fits func() (int, bool)
	// feedFor is for tests only: a feed of their own for a session while OpenRestream's heartbeat names none.
	feedFor func(session string) (Source, bool)
}

// OutputState is one output this machine holds, as `restream status` shows it. State is the sender's.
type OutputState struct {
	OutputID  string  `json:"output_id"`
	Epoch     int64   `json:"epoch"`
	Name      string  `json:"name,omitempty"`
	For       string  `json:"for,omitempty"` // the one who borrows this machine, for a place of theirs
	State     string  `json:"state"`
	Attempts  int     `json:"attempts"`
	LastError string  `json:"last_error,omitempty"`
	Waits     string  `json:"waits,omitempty"` // why it waits (a limit), in plain words
	Frame     int64   `json:"frame,omitempty"` // absent, never 0: ffmpeg 6 with -c copy counts no frames
	FPS       float64 `json:"fps,omitempty"`
	OutMS     int64   `json:"out_ms"`
	Kbps      float64 `json:"bitrate_kbps"`
}

// heartOut is one output of OpenRestream's heartbeat answer (server/api/own-machines.js).
type heartOut struct {
	ID        string `json:"id"`
	Epoch     int64  `json:"epoch"`
	SessionID string `json:"session_id"`
	Desired   string `json:"desired"`
	Feed      string `json:"feed"` // not sent yet: the route this machine pulls the session from (docs/restream.md)
	// For is not sent yet either (docs/restream.md, "Lend this machine"): the OpenVibe name of the one who borrows this
	// machine for this output; "" is the machine's own person. It is checked against the lends kept here (lend.go).
	For         string `json:"for"`
	Destination struct {
		Platform  string `json:"platform"`
		Name      string `json:"name"`
		ServerURL string `json:"server_url"`
		LatencyMS int    `json:"srt_latency_ms"`
	} `json:"destination"`
	Sealed struct {
		StreamKey     *sealedValue `json:"stream_key"`
		SRTPassphrase *sealedValue `json:"srt_passphrase"`
	} `json:"sealed"`
}

// held is one output on this machine, at one epoch.
type held struct {
	epoch         int64
	name, session string
	who           string // LendName of the one it is lent to; "" for the machine's own person
	at            slot
	cancel        context.CancelFunc
}

// mark is what was last reported of one output, and when.
type mark struct {
	what string
	at   time.Time
}

type session struct {
	feeds *feeds
	stop  context.CancelFunc
	users int
}

type ownWorker struct {
	opt                   OwnOptions
	base                  *url.URL
	s                     *Sender
	id                    string
	heartbeat, lease, cut time.Duration
	run                   *ecdh.PrivateKey
	mu                    sync.Mutex
	outs                  map[string]*held
	sessions              map[string]*session
	stale                 map[string]int64       // output → an epoch OpenRestream did not apply: never started again
	problems              map[string]OutputState // under mu: the panel's snapshot reads it while a request waits
	sent                  map[string]mark
	hold                  *leaseTimer        // cut after the last answered heartbeat was sent, on a timer of its own
	cleared               int64              // the lease's ends this loop has already stopped everything for
	signedIn              atomic.Bool        // w.id is set
	used                  map[string]float64 // output → the kbit/s it sent when it last ran here (a lend's upload)
	known                 []heartOut         // the last heartbeat's outputs, so a lend still ends while none is answered
	shown                 sync.Mutex         // one Status at a time
}

var (
	errSignInAgain = errors.New("OpenRestream let this machine go; it signs in again")
	errUnreachable = errors.New("could not reach OpenRestream")
	errTryLater    = errors.New("OpenRestream could not take this machine just now") // a 5xx or 429: tried again
)

// RunOwn is way A: this machine signs in as one of its person's own machines, runs the outputs OpenRestream gives it
// and sends a heartbeat every heartbeat_ms until ctx ends. The heartbeat is also the lease: most of lease_ms after the
// last answered one was sent, a timer of its own stops every output, even while a heartbeat or a report is still
// waiting for its answer, so a platform never gets two streams.
func RunOwn(ctx context.Context, opt OwnOptions) error {
	base, err := url.Parse(strings.TrimRight(opt.Base, "/"))
	if err != nil || base.Host == "" || (base.Scheme != "https" && !(base.Scheme == "http" && loopback(base.Hostname()))) {
		return errors.New("the restream server must be an https:// address")
	}
	if opt.HTTP == nil {
		opt.HTTP = &http.Client{Timeout: 15 * time.Second}
	}
	w := &ownWorker{opt: opt, base: base, s: New(opt.Sender), outs: map[string]*held{}, sessions: map[string]*session{},
		stale: map[string]int64{}, problems: map[string]OutputState{}, sent: map[string]mark{},
		used: map[string]float64{}}
	if err := w.register(ctx); err != nil {
		return err
	}
	// The panel's snapshot is written every showEvery on its own, not between OpenRestream's requests: one that waits
	// for its answer (up to 15 s each) never leaves places live and the panel saying nothing is sent.
	showCtx, endShow := context.WithCancel(ctx)
	shown := make(chan struct{})
	go func() {
		defer close(shown)
		t := time.NewTicker(showEvery)
		defer t.Stop()
		for sleepOrTick(showCtx, t.C) {
			w.show()
		}
	}()
	defer func() {
		endShow()
		<-shown // nothing is written after RunOwn returns (restream start then clears the snapshot)
		w.hold.stop()
		w.stopAll()
		w.s.procs.Wait() // no ffmpeg of this run is left: only then are the outputs given back
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if w.id != "" {
			_, _, _ = w.call(sctx, http.MethodPost, "/api/v1/own-machine/"+w.id+"/stop", nil, nil)
		}
	}()
	every := w.heartbeat
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		var err error
		if w.id == "" {
			err = w.register(ctx)
		} else if err = w.beat(ctx); errors.Is(err, errSignInAgain) {
			w.stopAll()
			w.s.procs.Wait() // the old epochs have stopped before a new run may be given them
			w.id = ""
			w.signedIn.Store(false)
			err = w.register(ctx)
		}
		if errors.Is(err, errUnreachable) || errors.Is(err, errTryLater) {
			err = nil // signed in again at the next heartbeat
		}
		if err != nil && ctx.Err() == nil {
			return err
		}
		if w.heartbeat != every { // signed in again with another heartbeat_ms
			every = w.heartbeat
			tick.Reset(every)
		}
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C:
				waiting = false
			}
		}
	}
}

// showEvery is how often the panel's snapshot is written whatever OpenRestream's heartbeat is (up to a minute) and
// however long its answers take: the panel takes a snapshot older than 15 s for a restream that ended.
var showEvery = 5 * time.Second

func sleepOrTick(ctx context.Context, c <-chan time.Time) bool {
	select {
	case <-ctx.Done():
		return false
	case <-c:
		return true
	}
}

// show gives Status what this machine holds now, one call at a time.
func (w *ownWorker) show() {
	if w.opt.Status == nil || !w.signedIn.Load() {
		return
	}
	w.shown.Lock()
	defer w.shown.Unlock()
	w.opt.Status(w.states(), w.s)
}

func (w *ownWorker) setProblem(id string, st OutputState) {
	w.mu.Lock()
	w.problems[id] = st
	w.mu.Unlock()
}

func (w *ownWorker) dropProblem(id string) {
	w.mu.Lock()
	delete(w.problems, id)
	w.mu.Unlock()
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// register signs this machine in with a new X25519 key for this run, kept only in memory.
func (w *ownWorker) register(ctx context.Context) error {
	run, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	var out struct {
		Machine     struct{ ID string } `json:"machine"`
		HeartbeatMS int64               `json:"heartbeat_ms"`
		LeaseMS     int64               `json:"lease_ms"`
	}
	sent := time.Now() // the first lease counts from here
	body := map[string]any{"seal_key": base64.RawURLEncoding.EncodeToString(run.PublicKey().Bytes()), "name": w.opt.Name, "release": w.opt.Version}
	if said := w.lendsSaid(); said != nil {
		body["lends"] = said
	}
	code, problem, err := w.call(ctx, http.MethodPost, "/api/v1/own-machine/register", body, &out)
	switch {
	case errors.Is(err, errUnreachable):
		return err
	case err != nil:
		return fmt.Errorf("%w (%v)", errUnreachable, err)
	case problem == "openre.own_machines_off":
		return errors.New("restreaming from your own machine is not switched on at OpenRestream yet")
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return fmt.Errorf("OpenRestream did not take this machine's sign-in (HTTP %d): add it again on openvibe.bot/machines", code)
	case code >= 500 || code == http.StatusTooManyRequests:
		return fmt.Errorf("%w (HTTP %d)", errTryLater, code)
	case code != http.StatusCreated && code != http.StatusOK:
		return fmt.Errorf("OpenRestream did not take this machine (HTTP %d)", code)
	case out.Machine.ID == "" || strings.ContainsAny(out.Machine.ID, "/?#% ") || len(out.Machine.ID) > 100:
		return errors.New("OpenRestream answered without a machine id")
	}
	heartbeat, lease, err := grant(out.HeartbeatMS, out.LeaseMS)
	if err != nil {
		return err
	}
	w.id, w.run, w.heartbeat, w.lease = out.Machine.ID, run, heartbeat, lease
	w.signedIn.Store(true)
	w.cut = max(w.lease-2*w.heartbeat, w.lease/2) // stopped before OpenRestream may give the outputs to another machine
	if w.hold != nil {
		w.hold.stop()
	}
	w.hold, w.cleared = newLeaseTimer(ctx, w.cut, sent), 0
	return nil
}

// minHeartbeat is the shortest heartbeat this machine keeps to.
const minHeartbeat = 200 * time.Millisecond

// grant is the heartbeat and lease this machine keeps to. The lease is never longer than OpenRestream granted (it may
// give the outputs to another machine once it is over, so holding on longer could send one platform two streams); it
// is only ever cut, to 10 minutes. An answer without a lease (or with 0) is refused: this machine never makes one up.
// The heartbeat is cut instead, to a fifth of the lease, so at least three heartbeats fit before this machine stops
// its outputs (at lease − 2 × heartbeat): two may be lost. A lease too short for that is refused.
func grant(heartbeatMS, leaseMS int64) (heartbeat, lease time.Duration, err error) {
	if leaseMS <= 0 { // no lease granted is no lease
		return 0, 0, errors.New("OpenRestream granted no restream lease, so this machine cannot know how long it may send")
	}
	heartbeat = clamp(time.Duration(heartbeatMS)*time.Millisecond, minHeartbeat, time.Minute, 2*time.Second)
	lease = min(time.Duration(leaseMS)*time.Millisecond, 10*time.Minute)
	if heartbeat = min(heartbeat, lease/5); heartbeat < minHeartbeat {
		return 0, 0, fmt.Errorf("OpenRestream granted a restream lease of %d ms, too short for this machine to keep (at least %d ms)",
			leaseMS, 5*minHeartbeat.Milliseconds())
	}
	return heartbeat, lease, nil
}

func clamp(d, lo, hi, zero time.Duration) time.Duration {
	if d <= 0 {
		return zero
	}
	return min(max(d, lo), hi)
}

// beat is one heartbeat: it keeps the lease, says what this machine should run, and then each output is reported.
func (w *ownWorker) beat(ctx context.Context) error {
	w.catchUp()
	sent := w.hold.mark()
	var hb struct {
		Outputs *[]heartOut `json:"outputs"`
	}
	var body any
	said := map[string]any{}
	if w.opt.Fits != nil {
		if n, ok := w.opt.Fits(); ok {
			said["fits"] = min(max(n, 0), 1000)
		}
	}
	if lends := w.lendsSaid(); lends != nil {
		said["lends"] = lends
	}
	if len(said) > 0 {
		body = said
	}
	code, _, err := w.call(ctx, http.MethodPost, "/api/v1/own-machine/"+w.id+"/heartbeat", body, &hb)
	switch {
	case err != nil:
	case code == http.StatusOK && hb.Outputs == nil: // not OpenRestream's answer (it always lists them): no answer
	case code == http.StatusOK:
		// A late answer renews nothing, and the outputs it names start only under a lease that held from its send
		// until now: an answer to a heartbeat sent before the lease ran out is thrown away.
		w.hold.renew(sent)
		w.catchUp()
		w.known = *hb.Outputs
		if lctx := w.hold.live(sent); lctx != nil {
			w.reconcile(lctx, *hb.Outputs)
		}
	case code == http.StatusNotFound:
		return errSignInAgain
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return fmt.Errorf("OpenRestream refused this machine (HTTP %d)", code)
	}
	w.holdLends() // a lend that ended stops its places now, even when OpenRestream did not answer
	w.catchUp()
	if err := w.reportAll(ctx); err != nil {
		return err
	}
	w.catchUp()
	w.show()
	return nil
}

// catchUp forgets every output and the feeds once for each time the lease ran out. The lease's timer already
// cancelled them (OpenRestream may give these outputs to another machine now); this only clears what this loop holds,
// so they start again, fresh, from the next answered heartbeat.
func (w *ownWorker) catchUp() {
	if n := w.hold.ends(); n != w.cleared {
		w.stopAll()
		w.cleared = n
	}
}

// leaseTimer is this machine's hold on its outputs. It holds until d after the last answered heartbeat was sent (not
// answered: a late answer never stretches it) and runs out on a timer of its own, whatever the loop is waiting for.
// Every output and its feed run on its context, so running out cancels them all at once.
type leaseTimer struct {
	mu     sync.Mutex
	parent context.Context
	d      time.Duration
	ctx    context.Context // nil while the lease is out
	cancel context.CancelFunc
	until  time.Time
	ended  int64 // how many times it ran out
	timer  *time.Timer
}

// sendMark is when a request was sent, and under which lease.
type sendMark struct {
	ended int64
	at    time.Time
}

func newLeaseTimer(parent context.Context, d time.Duration, sent time.Time) *leaseTimer {
	l := &leaseTimer{parent: parent, d: d, until: sent.Add(d)}
	l.ctx, l.cancel = context.WithCancel(parent)
	l.mu.Lock() // the timer may fire at once: it waits here until l.timer is set
	l.timer = time.AfterFunc(time.Until(l.until), l.expire)
	l.mu.Unlock()
	return l
}

func (l *leaseTimer) expire() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx != nil && time.Now().Before(l.until) { // renewed while this timer was firing
		l.timer.Reset(time.Until(l.until))
		return
	}
	l.endLocked(time.Now())
}

// endLocked ends the lease if its time is up, at once, even before its timer fires.
func (l *leaseTimer) endLocked(now time.Time) {
	if l.ctx != nil && !now.Before(l.until) {
		l.cancel()
		l.ctx, l.cancel = nil, nil
		l.ended++
	}
}

func (l *leaseTimer) mark() sendMark {
	l.mu.Lock()
	defer l.mu.Unlock()
	return sendMark{ended: l.ended, at: time.Now()}
}

// live is the context to start outputs on, for an answer to a request sent at m: nil if the lease is out now or ran
// out at any time since m.
func (l *leaseTimer) live(m sendMark) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.endLocked(time.Now())
	if l.ctx == nil || l.ended != m.ended {
		return nil
	}
	return l.ctx
}

// renew is an answered heartbeat sent at m: the lease holds until d after it was sent. One sent before the lease last
// ran out, or answered only after its own d went by, renews nothing.
func (l *leaseTimer) renew(m sendMark) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.endLocked(now)
	until := m.at.Add(l.d)
	if m.ended != l.ended || !now.Before(until) || l.parent.Err() != nil {
		return
	}
	if l.ctx == nil {
		l.ctx, l.cancel = context.WithCancel(l.parent)
	}
	if until.After(l.until) {
		l.until = until
	}
	l.timer.Reset(time.Until(l.until))
}

func (l *leaseTimer) ends() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ended
}

// stop ends the lease for good (the run ends, or this machine signs in again); nil is a lease never held.
func (l *leaseTimer) stop() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.timer.Stop()
	if l.cancel != nil {
		l.cancel()
	}
	l.ctx, l.cancel = nil, nil
}

// reconcile starts what OpenRestream wants running here and stops what it no longer wants.
func (w *ownWorker) reconcile(ctx context.Context, outs []heartOut) {
	want, listed := map[string]heartOut{}, map[string]heartOut{}
	no := w.lent(outs) // a borrower's output that may not run here now is not wanted here: it stops, and says why
	for _, o := range outs {
		listed[o.ID] = o
		if _, refused := no[o.ID]; !refused && w.wanted(o) {
			want[o.ID] = o
		}
	}
	for id := range w.stale {
		if _, ok := listed[id]; !ok {
			delete(w.stale, id)
		}
	}
	w.mu.Lock()
	for id, p := range w.problems {
		if o, ok := want[id]; !ok || o.Epoch != p.Epoch {
			delete(w.problems, id)
		}
	}
	for id, st := range no {
		w.problems[id] = st
	}
	var drop []*held
	ids := []string{}
	for id, h := range w.outs {
		if o, ok := want[id]; !ok || o.Epoch != h.epoch {
			drop, ids = append(drop, h), append(ids, id)
		}
	}
	w.mu.Unlock()
	for i, id := range ids {
		w.stop(id)
		// Stopped as asked, said once, at the epoch OpenRestream lists: it raises the epoch when a stream ends, so a
		// 'stop' at a higher epoch than the one held is this output's end too, and a report at the old epoch is not applied.
		if o, ok := listed[id]; ok && o.Epoch >= drop[i].epoch && o.Desired != "run" {
			w.setProblem(id, OutputState{OutputID: id, Epoch: o.Epoch, Name: drop[i].name, For: drop[i].who, State: "stopped"})
		}
	}
	for id, o := range want {
		w.mu.Lock()
		_, on := w.outs[id]
		w.mu.Unlock()
		if on {
			continue
		}
		name := o.Destination.Name
		if name == "" {
			name = o.ID
		}
		src, err := w.feedOf(o)
		if err != nil {
			w.setProblem(id, OutputState{OutputID: id, Epoch: o.Epoch, Name: name, For: LendName(o.For), State: "retrying", LastError: err.Error()})
			continue
		}
		p, err := w.place(o, name)
		if err != nil {
			w.setProblem(id, OutputState{OutputID: id, Epoch: o.Epoch, Name: name, For: LendName(o.For), State: "failed", LastError: err.Error()})
			continue
		}
		w.dropProblem(id)
		w.start(ctx, o, p, src)
	}
}

// wanted: OpenRestream wants this output to run, at an epoch this machine may still run.
func (w *ownWorker) wanted(o heartOut) bool {
	return o.Desired == "run" && o.ID != "" && o.Epoch > 0 && w.stale[o.ID] != o.Epoch
}

// feedOf is where an output's session comes from. OpenRestream names none yet (docs/restream.md, "The feed").
func (w *ownWorker) feedOf(o heartOut) (Source, error) {
	if o.Feed != "" {
		return w.pulled(o.Feed, o.SessionID)
	}
	if w.opt.feedFor != nil {
		if src, ok := w.opt.feedFor(o.SessionID); ok {
			return src, nil
		}
	}
	return Source{}, errors.New("OpenRestream gives this machine no feed of the stream yet")
}

// pulled is the proposed feed route: only this machine's own path for that session on OpenRestream's origin, pulled
// by Link with its token in the header (ffmpeg never sees it) and read by ffmpeg as FLV on its stdin.
func (w *ownWorker) pulled(path, sessionID string) (Source, error) {
	if sessionID == "" || strings.ContainsAny(sessionID, "/?#%. ") || path != "/api/v1/own-machine/"+w.id+"/sessions/"+sessionID+"/feed" {
		return Source{}, errors.New("the feed is not this machine's own route at OpenRestream")
	}
	stream := &http.Client{Transport: w.opt.HTTP.Transport} // no overall timeout: the answer is the live stream
	open := func(ctx context.Context) (io.ReadCloser, error) {
		rctx, cancel := context.WithCancel(ctx)
		slow := time.AfterFunc(15*time.Second, cancel) // the answer starts within 15 s, or this try ends
		resp, err := w.do(rctx, stream, http.MethodGet, path, nil)
		slow.Stop()
		if err != nil {
			cancel()
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			cancel()
			return nil, fmt.Errorf("the feed answered HTTP %d", resp.StatusCode)
		}
		return cancelOnClose{resp.Body, cancel}, nil
	}
	return Source{URL: w.base.String() + path, Open: open}, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error { err := c.ReadCloser.Close(); c.cancel(); return err }

// place is what one output needs on this machine: its key opened in memory, bound to this machine, output and epoch.
func (w *ownWorker) place(o heartOut, name string) (Place, error) {
	if o.Sealed.StreamKey == nil {
		return Place{}, errors.New("this place has no key at OpenRestream")
	}
	at := w.id + "/" + o.ID + "/" + strconv.FormatInt(o.Epoch, 10) + "/"
	key, err := openSealed(o.Sealed.StreamKey, w.run, at+"stream_key")
	if err != nil {
		return Place{}, err
	}
	p := Place{ID: name, Platform: o.Destination.Platform, Server: o.Destination.ServerURL, Key: string(key), LatencyMS: max(o.Destination.LatencyMS, 0),
		Lent: o.For != ""}
	clear(key)
	if o.Sealed.SRTPassphrase != nil {
		pass, err := openSealed(o.Sealed.SRTPassphrase, w.run, at+"srt_passphrase")
		if err != nil {
			return Place{}, err
		}
		p.Passphrase = string(pass)
		clear(pass)
	}
	return p, nil
}

func (w *ownWorker) start(ctx context.Context, o heartOut, p Place, src Source) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ss := w.sessions[o.SessionID]
	if ss == nil {
		fctx, cancel := context.WithCancel(ctx)
		ss = &session{feeds: w.s.feeds(fctx, src), stop: cancel}
		w.sessions[o.SessionID] = ss
	}
	ss.users++
	at := w.s.add(p.ID) // a state of its own for each epoch: an old one still stopping never writes over it
	octx, cancel := context.WithCancel(ctx)
	w.outs[o.ID] = &held{epoch: o.Epoch, name: p.ID, session: o.SessionID, who: LendName(o.For), at: at, cancel: cancel}
	f := ss.feeds
	w.s.procs.Add(1)
	go func() { defer w.s.procs.Done(); w.s.place(octx, at, p, f) }()
}

// stop ends one output now, and its session's feed with its last output; the caller never waits for an ffmpeg.
func (w *ownWorker) stop(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	h := w.outs[id]
	if h == nil {
		return
	}
	delete(w.outs, id)
	h.cancel()
	if ss := w.sessions[h.session]; ss != nil {
		if ss.users--; ss.users <= 0 {
			ss.stop()
			delete(w.sessions, h.session)
		}
	}
}

func (w *ownWorker) stopAll() {
	w.mu.Lock()
	ids := make([]string, 0, len(w.outs))
	for id := range w.outs {
		ids = append(ids, id)
	}
	w.mu.Unlock()
	for _, id := range ids {
		w.stop(id)
	}
	w.mu.Lock()
	clear(w.problems)
	w.mu.Unlock()
}

// wireState is the sender's state in OpenRestream's words: starting, live, error (still tried), failed or stopped.
func wireState(s string) string {
	switch s {
	case "starting", "live", "failed", "stopped":
		return s
	case "refused":
		return "failed"
	}
	return "error" // retrying, or waiting for a limit
}

// reportAll reports each output whose state changed, and a live one's progress every 5 s. A report OpenRestream does
// not apply is of an epoch that is no longer this machine's: that output stops at once and is never started again.
func (w *ownWorker) reportAll(ctx context.Context) error {
	now, seen := time.Now(), map[string]bool{}
	for _, st := range w.states() {
		seen[st.OutputID] = true
		state := wireState(st.State)
		what := strconv.FormatInt(st.Epoch, 10) + "\x00" + state + "\x00" + st.LastError
		if m := w.sent[st.OutputID]; m.what == what && (state != "live" || now.Sub(m.at) < 5*time.Second) {
			continue
		}
		body := map[string]any{"epoch": st.Epoch, "state": state, "last_error": st.LastError}
		if state == "live" {
			body["progress"] = progressReport(st)
		}
		var out struct {
			Applied *bool `json:"applied"`
		}
		code, _, err := w.call(ctx, http.MethodPost, "/api/v1/own-machine/"+w.id+"/outputs/"+url.PathEscape(st.OutputID)+"/report", body, &out)
		switch {
		case err != nil:
		case code == http.StatusNotFound:
			return errSignInAgain
		case code == http.StatusOK && out.Applied == nil: // not OpenRestream's answer: as if none came, sent again
		case code == http.StatusOK && !*out.Applied:
			w.stale[st.OutputID] = st.Epoch
			w.stop(st.OutputID)
			w.dropProblem(st.OutputID)
		case code == http.StatusOK:
			w.sent[st.OutputID] = mark{what, now}
		}
	}
	for id := range w.sent {
		if !seen[id] {
			delete(w.sent, id)
		}
	}
	return nil
}

// states is every output this machine holds now, and every one it could not start.
func (w *ownWorker) states() []OutputState {
	out := []OutputState{}
	w.mu.Lock()
	for id, h := range w.outs {
		st := w.s.state(h.at)
		out = append(out, OutputState{OutputID: id, Epoch: h.epoch, Name: h.name, For: h.who, State: st.State, Attempts: st.Attempts,
			LastError: st.LastError, Waits: st.Waits, Frame: st.Frame, FPS: st.FPS, OutMS: st.OutMS, Kbps: st.Kbps})
	}
	for _, p := range w.problems {
		out = append(out, p)
	}
	w.mu.Unlock()
	return out
}

// call is one JSON request to OpenRestream with this machine's token: the status, a problem's code, or an error
// that never quotes an answer.
func (w *ownWorker) call(ctx context.Context, method, path string, body, into any) (int, string, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, "", err
		}
		rd = bytes.NewReader(b)
	}
	resp, err := w.do(ctx, w.opt.HTTP, method, path, rd)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var p struct{ Code string }
		_ = json.Unmarshal(raw, &p)
		return resp.StatusCode, p.Code, nil
	}
	if into != nil && len(raw) > 0 && json.Unmarshal(raw, into) != nil {
		return resp.StatusCode, "", errors.New("OpenRestream answered with something that is not JSON")
	}
	return resp.StatusCode, "", nil
}

func (w *ownWorker) do(ctx context.Context, c *http.Client, method, path string, body io.Reader) (*http.Response, error) {
	tok, err := w.opt.Token(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, w.base.String()+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "openvibe-link/"+w.opt.Version)
	resp, err := c.Do(req)
	if err != nil {
		return nil, errUnreachable
	}
	return resp, nil
}

// progressReport is a live output's progress for OpenRestream. Frames and fps are left out while ffmpeg counts none
// (ffmpeg 6 with -c copy prints no frame= or fps=, or 0 for both, while the picture runs): a place that sends never
// shows "0 fps".
func progressReport(st OutputState) map[string]any {
	p := map[string]any{"kbps": st.Kbps}
	if st.Frame > 0 {
		p["frames"] = st.Frame
	}
	if st.FPS > 0 {
		p["fps"] = st.FPS
	}
	return p
}

// readProgress reads one ffmpeg's -progress lines into its place's state and calls live once, when the place is
// taking the stream: at the end of a block, its time out and the bytes it wrote both past 0. Frames never decide it, since ffmpeg 6 with
// -c copy counts none.
func readProgress(s *Sender, at slot, r io.Reader, live func()) {
	sc := bufio.NewScanner(r)
	var outUS, bytes int64
	said := false
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		progress(s, at, k, v)
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		switch {
		case err != nil:
		case k == "out_time_us":
			outUS = n
		case k == "total_size":
			bytes = n
		}
		if k == "progress" && !said && outUS > 0 && bytes > 0 { // each block ends with progress=continue or end
			said = true
			live()
		}
	}
}

// progress keeps what ffmpeg's -progress says about one place: its frames, fps, time out and bitrate. A frame count or
// fps of 0 stays 0, which every report leaves out.
func progress(s *Sender, at slot, k, v string) {
	switch k {
	case "frame":
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			s.set(at, func(st *State) { st.Frame = n })
		}
	case "fps":
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			s.set(at, func(st *State) { st.FPS = n })
		}
	case "out_time_us":
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			s.set(at, func(st *State) { st.OutMS = n / 1000 })
		}
	case "bitrate":
		if n, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v), "kbits/s"), 64); err == nil {
			s.set(at, func(st *State) { st.Kbps = n })
		}
	}
}
