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
	// feedFor is for tests only: a feed of their own for a session while OpenRestream's heartbeat names none.
	feedFor func(session string) (Source, bool)
}

// OutputState is one output this machine holds, as `restream status` shows it. State is the sender's.
type OutputState struct {
	OutputID  string  `json:"output_id"`
	Epoch     int64   `json:"epoch"`
	Name      string  `json:"name,omitempty"`
	State     string  `json:"state"`
	Attempts  int     `json:"attempts"`
	LastError string  `json:"last_error,omitempty"`
	Waits     string  `json:"waits,omitempty"` // why it waits (a limit), in plain words
	Frame     int64   `json:"frame"`
	FPS       float64 `json:"fps"`
	OutMS     int64   `json:"out_ms"`
	Kbps      float64 `json:"bitrate_kbps"`
}

// heartOut is one output of OpenRestream's heartbeat answer (server/api/own-machines.js).
type heartOut struct {
	ID          string `json:"id"`
	Epoch       int64  `json:"epoch"`
	SessionID   string `json:"session_id"`
	Desired     string `json:"desired"`
	Feed        string `json:"feed"` // not sent yet: the route this machine pulls the session from (docs/restream.md)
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
	idx           int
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
	stale                 map[string]int64 // output → an epoch OpenRestream did not apply: never started again
	problems              map[string]OutputState
	sent                  map[string]mark
	lastOK                time.Time // when the last answered heartbeat was sent
}

var (
	errSignInAgain = errors.New("OpenRestream let this machine go; it signs in again")
	errUnreachable = errors.New("could not reach OpenRestream")
)

// RunOwn is way A: this machine signs in as one of its person's own machines, runs the outputs OpenRestream gives it
// and sends a heartbeat every heartbeat_ms until ctx ends. The heartbeat is also the lease: without an answered one
// for most of lease_ms it stops every output by itself, so a platform never gets two streams.
func RunOwn(ctx context.Context, opt OwnOptions) error {
	base, err := url.Parse(strings.TrimRight(opt.Base, "/"))
	if err != nil || base.Host == "" || (base.Scheme != "https" && !(base.Scheme == "http" && loopback(base.Hostname()))) {
		return errors.New("the restream server must be an https:// address")
	}
	if opt.HTTP == nil {
		opt.HTTP = &http.Client{Timeout: 15 * time.Second}
	}
	w := &ownWorker{opt: opt, base: base, s: New(opt.Sender), outs: map[string]*held{}, sessions: map[string]*session{},
		stale: map[string]int64{}, problems: map[string]OutputState{}, sent: map[string]mark{}}
	if err := w.register(ctx); err != nil {
		return err
	}
	defer func() {
		w.stopAll()
		w.s.procs.Wait() // no ffmpeg of this run is left: only then are the outputs given back
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if w.id != "" {
			_, _, _ = w.call(sctx, http.MethodPost, "/api/v1/own-machine/"+w.id+"/stop", nil, nil)
		}
	}()
	tick := time.NewTicker(w.heartbeat)
	defer tick.Stop()
	show := time.NewTicker(showEvery) // the panel takes a snapshot older than 15 s for a restream that ended
	defer show.Stop()
	for {
		var err error
		if w.id == "" {
			err = w.register(ctx)
		} else if err = w.beat(ctx); errors.Is(err, errSignInAgain) {
			w.stopAll()
			w.s.procs.Wait() // the old epochs have stopped before a new run may be given them
			w.id = ""
			err = w.register(ctx)
		}
		if errors.Is(err, errUnreachable) {
			err = nil // signed in again at the next heartbeat
		}
		if err != nil && ctx.Err() == nil {
			return err
		}
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C:
				waiting = false
			case <-show.C:
				if opt.Status != nil && w.id != "" {
					opt.Status(w.states(), w.s)
				}
			}
		}
	}
}

// showEvery is how often the panel's snapshot is written whatever OpenRestream's heartbeat is (up to a minute).
var showEvery = 5 * time.Second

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
	code, problem, err := w.call(ctx, http.MethodPost, "/api/v1/own-machine/register", map[string]any{
		"seal_key": base64.RawURLEncoding.EncodeToString(run.PublicKey().Bytes()), "name": w.opt.Name, "release": w.opt.Version}, &out)
	switch {
	case errors.Is(err, errUnreachable):
		return err
	case err != nil:
		return fmt.Errorf("%w (%v)", errUnreachable, err)
	case problem == "openre.own_machines_off":
		return errors.New("restreaming from your own machine is not switched on at OpenRestream yet")
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return fmt.Errorf("OpenRestream did not take this machine's sign-in (HTTP %d): add it again on openvibe.bot/machines", code)
	case code != http.StatusCreated && code != http.StatusOK:
		return fmt.Errorf("OpenRestream did not take this machine (HTTP %d)", code)
	case out.Machine.ID == "" || strings.ContainsAny(out.Machine.ID, "/?#% ") || len(out.Machine.ID) > 100:
		return errors.New("OpenRestream answered without a machine id")
	}
	w.id, w.run = out.Machine.ID, run
	w.heartbeat = clamp(time.Duration(out.HeartbeatMS)*time.Millisecond, 200*time.Millisecond, time.Minute, 2*time.Second)
	w.lease = clamp(time.Duration(out.LeaseMS)*time.Millisecond, 3*w.heartbeat, 10*time.Minute, 15*time.Second)
	w.cut = max(w.lease-2*w.heartbeat, w.lease/2) // stopped before OpenRestream may give the outputs to another machine
	w.lastOK = time.Now()
	return nil
}

func clamp(d, lo, hi, zero time.Duration) time.Duration {
	if d <= 0 {
		return zero
	}
	return min(max(d, lo), hi)
}

// beat is one heartbeat: it keeps the lease, says what this machine should run, and then each output is reported.
func (w *ownWorker) beat(ctx context.Context) error {
	sent := time.Now()
	var hb struct {
		Outputs []heartOut `json:"outputs"`
	}
	code, _, err := w.call(ctx, http.MethodPost, "/api/v1/own-machine/"+w.id+"/heartbeat", nil, &hb)
	switch {
	case err != nil:
	case code == http.StatusOK:
		w.lastOK = sent
		w.reconcile(ctx, hb.Outputs)
	case code == http.StatusNotFound:
		return errSignInAgain
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return fmt.Errorf("OpenRestream refused this machine (HTTP %d)", code)
	}
	if time.Since(w.lastOK) > w.cut {
		w.stopAll() // the lease is running out: OpenRestream may give these outputs to another machine
	}
	if err := w.reportAll(ctx); err != nil {
		return err
	}
	if w.opt.Status != nil {
		w.opt.Status(w.states(), w.s)
	}
	return nil
}

// reconcile starts what OpenRestream wants running here and stops what it no longer wants.
func (w *ownWorker) reconcile(ctx context.Context, outs []heartOut) {
	want, listed := map[string]heartOut{}, map[string]heartOut{}
	for _, o := range outs {
		listed[o.ID] = o
		if o.Desired == "run" && o.ID != "" && o.Epoch > 0 && w.stale[o.ID] != o.Epoch {
			want[o.ID] = o
		}
	}
	for id := range w.stale {
		if _, ok := listed[id]; !ok {
			delete(w.stale, id)
		}
	}
	for id, p := range w.problems {
		if o, ok := want[id]; !ok || o.Epoch != p.Epoch {
			delete(w.problems, id)
		}
	}
	w.mu.Lock()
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
		if o, ok := listed[id]; ok && o.Epoch == drop[i].epoch && o.Desired != "run" { // stopped as asked: said once
			w.problems[id] = OutputState{OutputID: id, Epoch: o.Epoch, Name: drop[i].name, State: "stopped"}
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
			w.problems[id] = OutputState{OutputID: id, Epoch: o.Epoch, Name: name, State: "retrying", LastError: err.Error()}
			continue
		}
		p, err := w.place(o, name)
		if err != nil {
			w.problems[id] = OutputState{OutputID: id, Epoch: o.Epoch, Name: name, State: "failed", LastError: err.Error()}
			continue
		}
		delete(w.problems, id)
		w.start(ctx, o, p, src)
	}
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
	p := Place{ID: name, Platform: o.Destination.Platform, Server: o.Destination.ServerURL, Key: string(key), LatencyMS: max(o.Destination.LatencyMS, 0)}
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
	idx := w.s.add(p.ID) // a state of its own for each epoch: an old one still stopping never writes over it
	octx, cancel := context.WithCancel(ctx)
	w.outs[o.ID] = &held{epoch: o.Epoch, name: p.ID, session: o.SessionID, idx: idx, cancel: cancel}
	f := ss.feeds
	w.s.procs.Add(1)
	go func() { defer w.s.procs.Done(); w.s.place(octx, idx, p, f) }()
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
	clear(w.problems)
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
			body["progress"] = map[string]any{"frames": st.Frame, "fps": st.FPS, "kbps": st.Kbps}
		}
		var out struct {
			Applied bool `json:"applied"`
		}
		code, _, err := w.call(ctx, http.MethodPost, "/api/v1/own-machine/"+w.id+"/outputs/"+url.PathEscape(st.OutputID)+"/report", body, &out)
		switch {
		case err != nil:
		case code == http.StatusNotFound:
			return errSignInAgain
		case code == http.StatusOK && !out.Applied:
			w.stale[st.OutputID] = st.Epoch
			w.stop(st.OutputID)
			delete(w.problems, st.OutputID)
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
	all := w.s.States()
	out := []OutputState{}
	w.mu.Lock()
	for id, h := range w.outs {
		st := all[h.idx]
		out = append(out, OutputState{OutputID: id, Epoch: h.epoch, Name: h.name, State: st.State, Attempts: st.Attempts,
			LastError: st.LastError, Waits: st.Waits, Frame: st.Frame, FPS: st.FPS, OutMS: st.OutMS, Kbps: st.Kbps})
	}
	w.mu.Unlock()
	for _, p := range w.problems {
		out = append(out, p)
	}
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

// progress keeps what ffmpeg's -progress says about one place: its frames, fps, time out and bitrate.
func progress(s *Sender, i int, k, v string) {
	switch k {
	case "frame":
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			s.set(i, func(st *State) { st.Frame = n })
		}
	case "fps":
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			s.set(i, func(st *State) { st.FPS = n })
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
