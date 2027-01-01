package restream

import (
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
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/lockeropen"
)

// OwnOptions are what way A needs from this machine (docs/restream.md, "Way A"). Nothing here comes from the network.
type OwnOptions struct {
	Base     string                                // the coordinator's origin: https://openre.stream
	Token    func(context.Context) (string, error) // this machine's own credential, for the Authorization header only
	Machine  string                                // this machine's lnk_… id
	Version  string
	Encoders []string
	// Here is the places whose keys are kept only on this machine and that are on, read again at every report, so a
	// place turned off here stops within one report.
	Here   func() []Place
	Sender Options
	HTTP   *http.Client
	// Status gets every output's state after each report, for `restream status`. It never holds a key.
	Status func([]OutputState)
}

// OutputState is one output as it is reported to OpenVibe.
type OutputState struct {
	OutputID  string  `json:"output_id"`
	Epoch     int64   `json:"epoch"`
	Name      string  `json:"name,omitempty"`
	State     string  `json:"state"`
	Attempts  int     `json:"attempts"`
	LastError string  `json:"last_error,omitempty"`
	Frame     int64   `json:"frame"`
	OutMS     int64   `json:"out_ms"`
	Kbps      float64 `json:"bitrate_kbps"`
}

type output struct {
	OutputID string `json:"output_id"`
	Epoch    int64  `json:"epoch"`
	Desired  string `json:"desired"`
	Order    int    `json:"order"`
	Platform string `json:"platform"`
	Name     string `json:"name"`
	Need     string `json:"need"`
	Sealed   string `json:"sealed"`
	KeysHere bool   `json:"keys_here"`
}

// running is one output on this machine, at one epoch.
type running struct {
	epoch    int64
	name     string
	idx      int
	keysHere bool
	here     Place  // a place kept here: what it was started with, key and all
	need     string // the output's need, for a place kept here that names none
	cancel   context.CancelFunc
}

type ownWorker struct {
	opt           OwnOptions
	base          *url.URL
	s             *Sender
	id            string
	generation    int64
	lease, report time.Duration
	private       lockeropen.JWK
	feed          string
	feeds         *feeds
	stopFeed      context.CancelFunc
	mu            sync.Mutex
	outs          map[string]*running
	stale         map[string]int64 // output → the epoch a 409 took from this machine: never started again
	problems      map[string]OutputState
	held          *lease
	cleared       int64 // the lease's ends this loop has already stopped everything for
}

// RunOwn is way A: this machine registers as its person's restream-own worker, runs the outputs OpenVibe gives it
// from the one feed, and reports every report_ms until ctx ends. lease_ms after the last good report was sent, its
// own timer stops every output, even while a request is still waiting for its answer, so a platform never gets two
// streams.
func RunOwn(ctx context.Context, opt OwnOptions) error {
	base, err := url.Parse(strings.TrimRight(opt.Base, "/"))
	if err != nil || base.Host == "" || (base.Scheme != "https" && !(base.Scheme == "http" && loopback(base.Hostname()))) {
		return errors.New("the restream server must be an https:// address")
	}
	if opt.HTTP == nil {
		opt.HTTP = &http.Client{Timeout: 15 * time.Second}
	}
	if opt.Here == nil {
		opt.Here = func() []Place { return nil }
	}
	w := &ownWorker{opt: opt, base: base, s: New(opt.Sender), outs: map[string]*running{},
		stale: map[string]int64{}, problems: map[string]OutputState{}}
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	pub := key.PublicKey().Bytes() // 0x04 || X || Y
	b64 := base64.RawURLEncoding.EncodeToString
	w.private = lockeropen.JWK{Kty: "EC", Crv: "P-256", X: b64(pub[1:33]), Y: b64(pub[33:]), D: b64(key.Bytes())}
	sent := time.Now()
	if err := w.register(ctx); err != nil {
		return err
	}
	w.held = newLease(ctx, w.lease, sent)
	defer func() { w.held.stop(); w.stopAll(); w.s.procs.Wait() }() // no ffmpeg outlives the run: each stops within its WaitDelay
	tick := time.NewTicker(w.report)
	defer tick.Stop()
	for {
		if err := w.once(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// here is the places kept on this machine that are on, as OpenVibe is told them: never a server or key.
func here(places []Place) []map[string]string {
	out := []map[string]string{}
	for _, p := range places {
		out = append(out, map[string]string{"name": p.ID, "platform": p.Platform})
	}
	return out
}

func (w *ownWorker) register(ctx context.Context) error {
	pub := map[string]string{"kty": "EC", "crv": "P-256", "x": w.private.X, "y": w.private.Y}
	var out struct {
		WorkerID   string `json:"worker_id"`
		Generation int64  `json:"generation"`
		LeaseMS    int64  `json:"lease_ms"`
		ReportMS   int64  `json:"report_ms"`
	}
	code, err := w.call(ctx, http.MethodPost, "/api/v1/own-workers/register", map[string]any{"machine": w.opt.Machine,
		"version": w.opt.Version, "run_key": pub, "here": here(w.opt.Here()),
		"can": map[string]any{"upload_kbps": 0, "encoders": w.opt.Encoders}}, &out)
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusCreated {
		return fmt.Errorf("OpenVibe did not take this machine as a restream worker (HTTP %d)", code)
	}
	if out.WorkerID == "" || strings.ContainsAny(out.WorkerID, "/?#% ") || len(out.WorkerID) > 100 {
		return errors.New("OpenVibe answered without a worker id")
	}
	lease, report, err := grant(out.LeaseMS, out.ReportMS)
	if err != nil {
		return err
	}
	w.id, w.generation, w.lease, w.report = out.WorkerID, out.Generation, lease, report
	return nil
}

// minReport is the shortest report interval this machine keeps to.
const minReport = 200 * time.Millisecond

// grant is the lease and report interval this machine keeps to. The lease is never longer than OpenVibe granted
// (OpenVibe may give the outputs to another machine once it is over, so holding on longer could send one platform
// two streams); it is only ever cut, to 10 minutes. The report interval is cut instead, to half the lease, so one
// report may be lost and the next still renews in time. A lease too short for that is refused.
func grant(leaseMS, reportMS int64) (lease, report time.Duration, err error) {
	if leaseMS <= 0 { // no lease granted is no lease: this machine never makes one up
		return 0, 0, errors.New("OpenVibe granted no restream lease, so this machine cannot know how long it may send")
	}
	report = clamp(time.Duration(reportMS)*time.Millisecond, minReport, time.Minute, 5*time.Second)
	lease = min(time.Duration(leaseMS)*time.Millisecond, 10*time.Minute)
	report = min(report, lease/2)
	if report < minReport {
		return 0, 0, fmt.Errorf("OpenVibe granted a restream lease of %d ms, too short for this machine to renew (at least %d ms)",
			leaseMS, 2*minReport.Milliseconds())
	}
	return lease, report, nil
}

func clamp(d, lo, hi, zero time.Duration) time.Duration {
	if d <= 0 {
		return zero
	}
	return min(max(d, lo), hi)
}

// once is one report: read the outputs, make this machine match them, then send progress (the heartbeat).
func (w *ownWorker) once(ctx context.Context) error {
	var list struct {
		Feed    *string  `json:"feed"`
		Outputs []output `json:"outputs"`
	}
	path := "/api/v1/own-workers/" + w.id
	w.catchUp()
	asked := w.held.mark()
	code, err := w.call(ctx, http.MethodGet, path+"/outputs?generation="+strconv.FormatInt(w.generation, 10), nil, &list)
	if err == nil && code == http.StatusOK {
		// An answer that arrives after the lease ran out (or that was asked for before it ran out) is thrown away:
		// the outputs start again only from an answer asked for and received under a lease renewed since.
		if lctx := w.held.live(asked); lctx != nil {
			w.reconcile(lctx, list.Feed, list.Outputs)
		}
	} else if err == nil && gone(code) {
		return fmt.Errorf("OpenVibe ended this machine's restream run (HTTP %d)", code)
	}
	w.catchUp()
	w.turnedOffHere(ctx)
	states, places := w.states(), here(w.opt.Here())
	var stale struct {
		Stale []string `json:"stale"`
	}
	sent := w.held.mark()
	code, err = w.call(ctx, http.MethodPost, path+"/progress", map[string]any{"generation": w.generation, "outputs": states, "here": places}, &stale)
	switch {
	case err != nil:
	case code == http.StatusConflict:
		w.held.renew(sent)
		for _, id := range stale.Stale {
			w.mu.Lock()
			if r := w.outs[id]; r != nil {
				w.stale[id] = r.epoch
			}
			w.mu.Unlock()
			w.stop(id) // at once: that epoch is somebody else's now
		}
	case code >= 200 && code < 300:
		w.held.renew(sent)
	case gone(code):
		return fmt.Errorf("OpenVibe ended this machine's restream run (HTTP %d)", code)
	}
	w.catchUp()
	if w.opt.Status != nil {
		w.opt.Status(w.states())
	}
	return nil
}

// catchUp forgets every output and the feed once for each time the lease ran out. The lease's timer already
// cancelled them (OpenVibe may give these outputs to another worker now); this only clears what this loop holds, so
// they start again, fresh, from the next good outputs answer.
func (w *ownWorker) catchUp() {
	if n := w.held.ends(); n != w.cleared {
		w.stopAll()
		w.cleared = n
	}
}

// lease is this machine's hold on its outputs. It holds until lease_ms after the last good report was sent (not
// answered: a late answer never stretches it) and runs out on a timer of its own, whatever the loop is waiting for.
// Every output and the feed run on its context, so running out cancels them all at once.
type lease struct {
	mu     sync.Mutex
	parent context.Context
	d      time.Duration
	ctx    context.Context // nil while the lease is out
	cancel context.CancelFunc
	until  time.Time
	ended  int64 // how many times it ran out
	timer  *time.Timer
}

// mark is when a request was sent, and under which lease.
type mark struct {
	ended int64
	at    time.Time
}

func newLease(parent context.Context, d time.Duration, sent time.Time) *lease {
	l := &lease{parent: parent, d: d, until: sent.Add(d)}
	l.ctx, l.cancel = context.WithCancel(parent)
	l.mu.Lock() // the timer may fire at once: it waits here until l.timer is set
	l.timer = time.AfterFunc(time.Until(l.until), l.expire)
	l.mu.Unlock()
	return l
}

func (l *lease) expire() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx != nil && time.Now().Before(l.until) { // renewed while this timer was firing
		l.timer.Reset(time.Until(l.until))
		return
	}
	l.endLocked(time.Now())
}

// endLocked ends the lease if its time is up, at once, even before its timer fires.
func (l *lease) endLocked(now time.Time) {
	if l.ctx != nil && !now.Before(l.until) {
		l.cancel()
		l.ctx, l.cancel = nil, nil
		l.ended++
	}
}

func (l *lease) mark() mark {
	l.mu.Lock()
	defer l.mu.Unlock()
	return mark{ended: l.ended, at: time.Now()}
}

// live is the context to start outputs on, for an answer to a request sent at m: nil if the lease is out now or ran
// out at any time since m.
func (l *lease) live(m mark) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.endLocked(time.Now())
	if l.ctx == nil || l.ended != m.ended {
		return nil
	}
	return l.ctx
}

// renew is a good report sent at m: the lease holds until lease_ms after it was sent. A report sent before the lease
// last ran out, or answered only after its own lease_ms went by, renews nothing.
func (l *lease) renew(m mark) {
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

func (l *lease) ends() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ended
}

func (l *lease) stop() {
	l.timer.Stop()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cancel != nil {
		l.cancel()
	}
	l.ctx, l.cancel = nil, nil
}

func gone(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusNotFound || code == http.StatusGone
}

// reconcile starts what OpenVibe wants running here and stops what it no longer wants.
func (w *ownWorker) reconcile(ctx context.Context, feed *string, outs []output) {
	f := ""
	if feed != nil {
		f = *feed
	}
	if f != w.feed {
		w.stopAll()
		w.feed = f
		if f != "" {
			src, err := w.source(f)
			if err != nil {
				w.feed = ""
				for _, o := range outs {
					w.problem(o, err.Error())
				}
				return
			}
			fctx, cancel := context.WithCancel(ctx)
			w.feeds, w.stopFeed = w.s.feeds(fctx, src), cancel
		}
	}
	want := map[string]output{}
	for _, o := range outs {
		if o.Desired == "run" && o.OutputID != "" && w.stale[o.OutputID] != o.Epoch {
			want[o.OutputID] = o
		}
	}
	w.mu.Lock()
	var drop []string
	for id, r := range w.outs {
		if o, ok := want[id]; !ok || o.Epoch != r.epoch {
			drop = append(drop, id)
		}
	}
	w.mu.Unlock()
	for _, id := range drop {
		w.stop(id)
	}
	for id := range w.problems {
		if _, ok := want[id]; !ok {
			delete(w.problems, id)
		}
	}
	for id, o := range want {
		w.mu.Lock()
		_, on := w.outs[id]
		w.mu.Unlock()
		if on {
			continue
		}
		if w.feeds == nil {
			w.problem(o, "this machine has no feed from OpenVibe yet")
			continue
		}
		p, err := w.place(o)
		if err != nil {
			w.problem(o, err.Error())
			continue
		}
		delete(w.problems, id)
		w.start(ctx, o, p)
	}
}

func (w *ownWorker) problem(o output, why string) {
	w.problems[o.OutputID] = OutputState{OutputID: o.OutputID, Epoch: o.Epoch, Name: o.Name, State: "failed", LastError: why}
}

// source checks the feed: RTMP or SRT from the coordinator's own host (or one under it), read with only the
// protocols it needs, so an address from the network can never make ffmpeg open a file on this machine.
func (w *ownWorker) source(feed string) (Source, error) {
	u, err := url.Parse(feed)
	bad := errors.New("the feed is not an address of OpenVibe's")
	if err != nil || u.User != nil || u.Hostname() == "" {
		return Source{}, bad
	}
	host, base := strings.ToLower(u.Hostname()), strings.ToLower(w.base.Hostname())
	if host != base && !strings.HasSuffix(host, "."+base) {
		return Source{}, bad
	}
	allow := map[string]string{"rtmp": "rtmp,tcp", "rtmps": "rtmps,rtmp,tcp,tls", "srt": "srt,udp"}[u.Scheme]
	if allow == "" {
		return Source{}, bad
	}
	return Source{URL: feed, Input: []string{"-protocol_whitelist", allow}}, nil
}

// place is what one output needs on this machine: its sealed server and key opened in memory, or the key kept here.
func (w *ownWorker) place(o output) (Place, error) {
	p := Place{ID: o.Name, Platform: o.Platform, Need: o.Need}
	if p.ID == "" {
		p.ID = o.OutputID
	}
	if o.KeysHere {
		if h, ok := kept(w.opt.Here(), o.Name, o.Platform, o.Need); ok {
			return h, nil
		}
		return Place{}, errors.New("this place's key is not on this machine, or it is turned off here")
	}
	raw, err := lockeropen.DecodeEnvelope(o.Sealed)
	if err != nil {
		return Place{}, errors.New("the place's sealed key could not be read")
	}
	plain, err := lockeropen.Open(raw, w.private, lockeropen.Subject{Type: "restream-own", ID: w.id})
	if err != nil {
		return Place{}, errors.New("the place's key was not sealed to this run")
	}
	var keys struct{ Server, Key string }
	err = json.Unmarshal(plain, &keys)
	for i := range plain {
		plain[i] = 0
	}
	if err != nil || keys.Server == "" || keys.Key == "" {
		return Place{}, errors.New("the place's sealed key is incomplete")
	}
	p.Server, p.Key = keys.Server, keys.Key
	return p, nil
}

// kept is the place kept here under that name and platform, with the output's need when it names none itself.
func kept(places []Place, name, platform, need string) (Place, bool) {
	for _, h := range places {
		if h.ID == name && h.Platform == platform {
			if h.Need == "" {
				h.Need = need
			}
			return h, true
		}
	}
	return Place{}, false
}

func (w *ownWorker) start(ctx context.Context, o output, p Place) {
	w.mu.Lock()
	defer w.mu.Unlock()
	idx := w.s.add(p.ID) // a state of its own for each epoch: an old one still stopping never writes over it
	octx, cancel := context.WithCancel(ctx)
	r := &running{epoch: o.Epoch, name: p.ID, idx: idx, keysHere: o.KeysHere, need: o.Need, cancel: cancel}
	if o.KeysHere {
		r.here = p
	}
	w.outs[o.OutputID] = r
	f := w.feeds
	w.s.procs.Add(1)
	go func() { defer w.s.procs.Done(); w.s.place(octx, idx, p, f) }()
}

// stop ends one output now; the caller never waits for its ffmpeg to go.
func (w *ownWorker) stop(id string) {
	w.mu.Lock()
	r := w.outs[id]
	delete(w.outs, id)
	w.mu.Unlock()
	if r != nil {
		r.cancel()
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
	if w.stopFeed != nil {
		w.stopFeed()
		w.feeds, w.stopFeed, w.feed = nil, nil, ""
	}
}

// turnedOffHere gives back an output whose key is kept here when the person turned it off (or removed it) here. One
// whose server, key or need was replaced here stops too, and starts again from the next outputs answer with the new
// one: it never keeps sending with what the person replaced.
func (w *ownWorker) turnedOffHere(ctx context.Context) {
	places := w.opt.Here()
	w.mu.Lock()
	var off, changed []string
	epochs := map[string]int64{}
	for id, r := range w.outs {
		if !r.keysHere {
			continue
		}
		if h, ok := kept(places, r.name, r.here.Platform, r.need); !ok {
			off, epochs[id] = append(off, id), r.epoch
		} else if h != r.here {
			changed = append(changed, id)
		}
	}
	w.mu.Unlock()
	for _, id := range changed {
		w.stop(id)
	}
	for _, id := range off {
		w.stop(id)
		_, _ = w.call(ctx, http.MethodPost, "/api/v1/own-workers/"+w.id+"/stop", map[string]any{"generation": w.generation,
			"output_id": id, "epoch": epochs[id], "reason": "turned off on this machine"}, nil)
	}
}

// states is every output this machine holds now, and every one it could not start, as OpenVibe is told.
func (w *ownWorker) states() []OutputState {
	all := w.s.States()
	out := []OutputState{}
	w.mu.Lock()
	for id, r := range w.outs {
		st := all[r.idx]
		out = append(out, OutputState{OutputID: id, Epoch: r.epoch, Name: r.name, State: st.State, Attempts: st.Attempts,
			LastError: st.LastError, Frame: st.Frame, OutMS: st.OutMS, Kbps: st.Kbps})
	}
	w.mu.Unlock()
	for _, p := range w.problems {
		out = append(out, p)
	}
	return out
}

// call is one JSON request to the coordinator with this machine's credential. Errors never quote an answer.
func (w *ownWorker) call(ctx context.Context, method, path string, body, into any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	tok, err := w.opt.Token(ctx)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, method, w.base.String()+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "openvibe-link/"+w.opt.Version)
	resp, err := w.opt.HTTP.Do(req)
	if err != nil {
		return 0, errors.New("could not reach OpenVibe's restream server")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if into != nil && len(raw) > 0 && (resp.StatusCode < 300 || resp.StatusCode == http.StatusConflict) {
		if json.Unmarshal(raw, into) != nil {
			return resp.StatusCode, errors.New("OpenVibe's restream server answered with something that is not JSON")
		}
	}
	return resp.StatusCode, nil
}

// progress keeps what ffmpeg's -progress says about one place: its frames, its time out and its bitrate.
func progress(s *Sender, i int, k, v string) {
	switch k {
	case "frame":
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			s.set(i, func(st *State) { st.Frame = n })
		}
	case "out_time_us":
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			s.set(i, func(st *State) { st.OutMS = n / 1000 })
		}
	case "bitrate":
		if n, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v), "kbits/s"), 64); err == nil {
			s.set(i, func(st *State) { st.Kbps = n })
		}
	}
}
