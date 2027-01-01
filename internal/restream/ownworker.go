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
	Here func() []Place
	// Lends is this machine's yes to carry others' places (lend.go), read again at every report: a lend ended in the
	// panel stops that person's places within one report.
	Lends  func() []Lend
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
	For       string  `json:"for,omitempty"` // the one who borrows this machine, for a place of theirs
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
	For      string `json:"for"` // "" is this machine's own person; else the one it is lent to
}

// running is one output on this machine, at one epoch.
type running struct {
	epoch    int64
	name     string
	idx      int
	keysHere bool
	who      string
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
	used          map[string]float64 // output → the kbit/s it sent when it last ran here (a lend's upload)
	known         []output           // the last outputs answer, so a lend still ends when OpenVibe does not answer
	lastOK        time.Time
}

// RunOwn is way A: this machine registers as its person's restream-own worker, runs the outputs OpenVibe gives it
// from the one feed, and reports every report_ms until ctx ends. Without a good report for lease_ms it stops every
// output by itself, so a platform never gets two streams.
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
	if opt.Lends == nil {
		opt.Lends = func() []Lend { return nil }
	}
	w := &ownWorker{opt: opt, base: base, s: New(opt.Sender), outs: map[string]*running{},
		stale: map[string]int64{}, problems: map[string]OutputState{}, used: map[string]float64{}}
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	pub := key.PublicKey().Bytes() // 0x04 || X || Y
	b64 := base64.RawURLEncoding.EncodeToString
	w.private = lockeropen.JWK{Kty: "EC", Crv: "P-256", X: b64(pub[1:33]), Y: b64(pub[33:]), D: b64(key.Bytes())}
	if err := w.register(ctx); err != nil {
		return err
	}
	defer func() { w.stopAll(); w.s.procs.Wait() }() // no ffmpeg outlives the run: each stops within its WaitDelay
	w.lastOK = time.Now()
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

func (w *ownWorker) register(ctx context.Context) error {
	here := []map[string]string{}
	for _, p := range w.opt.Here() {
		here = append(here, map[string]string{"name": p.ID, "platform": p.Platform}) // never its server or key
	}
	pub := map[string]string{"kty": "EC", "crv": "P-256", "x": w.private.X, "y": w.private.Y}
	var out struct {
		WorkerID   string `json:"worker_id"`
		Generation int64  `json:"generation"`
		LeaseMS    int64  `json:"lease_ms"`
		ReportMS   int64  `json:"report_ms"`
	}
	code, err := w.call(ctx, http.MethodPost, "/api/v1/own-workers/register", map[string]any{"machine": w.opt.Machine,
		"version": w.opt.Version, "run_key": pub, "here": here, "lends": w.lendsSaid(),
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
	w.id, w.generation = out.WorkerID, out.Generation
	w.report = clamp(time.Duration(out.ReportMS)*time.Millisecond, 200*time.Millisecond, time.Minute, 5*time.Second)
	w.lease = clamp(time.Duration(out.LeaseMS)*time.Millisecond, 2*w.report, 10*time.Minute, 6*w.report)
	return nil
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
	code, err := w.call(ctx, http.MethodGet, path+"/outputs?generation="+strconv.FormatInt(w.generation, 10), nil, &list)
	if err == nil && code == http.StatusOK {
		w.known = list.Outputs
		no := w.lent(list.Outputs)
		w.giveBack(ctx, no)
		w.reconcile(ctx, list.Feed, list.Outputs, no)
	} else if err == nil && gone(code) {
		return fmt.Errorf("OpenVibe ended this machine's restream run (HTTP %d)", code)
	} else {
		w.giveBack(ctx, w.lent(w.known))
	}
	w.turnedOffHere(ctx)
	states := w.states()
	var stale struct {
		Stale []string `json:"stale"`
	}
	code, err = w.call(ctx, http.MethodPost, path+"/progress", map[string]any{"generation": w.generation, "outputs": states, "lends": w.lendsSaid()}, &stale)
	switch {
	case err != nil:
	case code == http.StatusConflict:
		w.lastOK = time.Now()
		for _, id := range stale.Stale {
			w.mu.Lock()
			if r := w.outs[id]; r != nil {
				w.stale[id] = r.epoch
			}
			w.mu.Unlock()
			w.stop(id) // at once: that epoch is somebody else's now
		}
	case code >= 200 && code < 300:
		w.lastOK = time.Now()
	case gone(code):
		return fmt.Errorf("OpenVibe ended this machine's restream run (HTTP %d)", code)
	}
	if time.Since(w.lastOK) > w.lease {
		w.stopAll() // OpenVibe may give these outputs to another worker now
	}
	if w.opt.Status != nil {
		w.opt.Status(w.states())
	}
	return nil
}

func gone(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusNotFound || code == http.StatusGone
}

// reconcile starts what OpenVibe wants running here and stops what it no longer wants.
func (w *ownWorker) reconcile(ctx context.Context, feed *string, outs []output, no map[string]OutputState) {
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
			if n, ok := no[o.OutputID]; ok {
				w.problems[o.OutputID] = n
				continue
			}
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
		if _, ok := want[id]; !ok && no[id].State == "" {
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
	w.problems[o.OutputID] = OutputState{OutputID: o.OutputID, Epoch: o.Epoch, Name: o.Name, For: o.For, State: "failed", LastError: why}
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
	p := Place{ID: o.Name, Platform: o.Platform, Need: o.Need, Lent: o.For != ""}
	if p.ID == "" {
		p.ID = o.OutputID
	}
	if o.KeysHere {
		for _, h := range w.opt.Here() {
			if h.ID == o.Name && h.Platform == o.Platform {
				if h.Need == "" {
					h.Need = o.Need
				}
				return h, nil
			}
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

func (w *ownWorker) start(ctx context.Context, o output, p Place) {
	w.mu.Lock()
	defer w.mu.Unlock()
	idx := w.s.add(p.ID) // a state of its own for each epoch: an old one still stopping never writes over it
	octx, cancel := context.WithCancel(ctx)
	w.outs[o.OutputID] = &running{epoch: o.Epoch, name: p.ID, idx: idx, keysHere: o.KeysHere, who: LendName(o.For), cancel: cancel}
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

// turnedOffHere gives back an output whose key is kept here when the person turned it off (or removed it) here.
func (w *ownWorker) turnedOffHere(ctx context.Context) {
	on := map[string]bool{}
	for _, h := range w.opt.Here() {
		on[h.ID] = true
	}
	w.mu.Lock()
	var off []string
	epochs := map[string]int64{}
	for id, r := range w.outs {
		if r.keysHere && !on[r.name] {
			off, epochs[id] = append(off, id), r.epoch
		}
	}
	w.mu.Unlock()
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
		out = append(out, OutputState{OutputID: id, Epoch: r.epoch, Name: r.name, For: r.who, State: st.State, Attempts: st.Attempts,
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
