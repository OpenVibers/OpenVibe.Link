package restream

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/lockeropen"
)

// fakePlatform is platform() that also says when the real ffmpeg behind it ended (its publisher went away).
func fakePlatform(t *testing.T, ff, key string) (string, <-chan struct{}) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	cmd := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-listen", "1", "-i", "rtmp://127.0.0.1:"+port+"/live/"+key, "-c", "copy", "-f", "null", "-")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-ended })
	return "rtmp://127.0.0.1:" + port + "/live", ended
}

// fakeFeed is OpenRestream's one feed: a real ffmpeg serving the clip over RTMP to the one reader that plays it.
func fakeFeed(t *testing.T, ff, clip string) string {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	cmd := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-re", "-stream_loop", "-1", "-i", clip, "-c", "copy", "-f", "flv", "-listen", "1", "rtmp://127.0.0.1:"+port+"/feed/run")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	time.Sleep(300 * time.Millisecond) // it listens
	return "rtmp://127.0.0.1:" + port + "/feed/run"
}

type progressBody struct {
	Generation int64               `json:"generation"`
	Outputs    []OutputState       `json:"outputs"`
	Here       []map[string]string `json:"here"`
}

// coordinator is a fake of docs/restream.md's way A, as OpenRestream is building it.
type coordinator struct {
	mu       sync.Mutex
	register []byte
	runKey   lockeropen.JWK
	outputs  func(lockeropen.JWK) []map[string]any
	feed     string
	reports  []progressBody
	stale    []string
	stops    []map[string]any
	// hold, if set, is called before a request is read: it keeps the answer back as a slow network would.
	hold func(path string) bool
	// reported, if set, gets every progress report as it arrives.
	reported chan progressBody
	// reportMS is the report_ms register grants with lease_ms 3000: 200 when unset.
	reportMS int64
	// progressAt is when the last progress report came in that was not held: at or after it was sent.
	progressAt time.Time
}

func (c *coordinator) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer node-token-test" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	arrived := time.Now()
	c.mu.Lock()
	hold := c.hold
	c.mu.Unlock()
	held := false
	if hold != nil {
		held = hold(r.URL.Path)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var body map[string]json.RawMessage
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch r.URL.Path {
	case "/api/v1/own-workers/register":
		c.register, _ = json.Marshal(body)
		_ = json.Unmarshal(body["run_key"], &c.runKey)
		report := c.reportMS
		if report == 0 {
			report = 200
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"worker_id": "row_1", "generation": 3, "lease_ms": 3000, "report_ms": report})
	case "/api/v1/own-workers/row_1/outputs":
		if r.URL.Query().Get("generation") != "3" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"feed": c.feed, "outputs": c.outputs(c.runKey)})
	case "/api/v1/own-workers/row_1/progress":
		var p progressBody
		raw, _ := json.Marshal(body)
		_ = json.Unmarshal(raw, &p)
		c.reports = append(c.reports, p)
		if !held {
			c.progressAt = arrived
		}
		if c.reported != nil {
			select {
			case c.reported <- p:
			default:
			}
		}
		if len(c.stale) > 0 {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"stale": c.stale})
			c.stale = nil
		}
	case "/api/v1/own-workers/row_1/stop":
		stop := map[string]any{}
		raw, _ := json.Marshal(body)
		_ = json.Unmarshal(raw, &stop)
		c.stops = append(c.stops, stop)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (c *coordinator) last() map[string]OutputState {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := map[string]OutputState{}
	if len(c.reports) > 0 {
		for _, o := range c.reports[len(c.reports)-1].Outputs {
			m[o.OutputID] = o
		}
	}
	return m
}

func waitFor(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(d); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited %s for: %s", d, what)
		}
	}
}

func seal(t *testing.T, to lockeropen.JWK, worker, server, key string) string {
	plain, _ := json.Marshal(map[string]string{"server": server, "key": key})
	env, err := lockeropen.Seal(plain, lockeropen.Subject{Type: "restream-own", ID: worker}, to, lockeropen.SealOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(env)
}

func TestWayARunsTheOutputsOpenVibeGivesAndStopsOneAtOnceOnAStaleEpoch(t *testing.T) {
	ff, clip := testClip(t)
	sealedKey, hereKey := "fake-sealed-key-1", "fake-here-key-22"
	sealedServer, sealedEnded := fakePlatform(t, ff, sealedKey)
	hereServer, hereEnded := fakePlatform(t, ff, hereKey)
	c := &coordinator{feed: fakeFeed(t, ff, clip)}
	c.outputs = func(k lockeropen.JWK) []map[string]any {
		return []map[string]any{
			{"output_id": "out_sealed", "epoch": 7, "desired": "run", "order": 0, "platform": "custom", "name": "Sealed",
				"sealed": seal(t, k, "row_1", sealedServer, sealedKey)},
			{"output_id": "out_here", "epoch": 2, "desired": "run", "order": 1, "platform": "custom", "name": "home", "keys_here": true},
			{"output_id": "out_wrong", "epoch": 1, "desired": "run", "order": 2, "platform": "custom", "name": "Wrong",
				"sealed": seal(t, k, "row_someone_else", sealedServer, sealedKey)},
		}
	}
	srv := httptest.NewServer(c)
	defer srv.Close()
	var on atomic.Bool
	on.Store(true)
	var mu sync.Mutex
	var spawned []string
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Machine: "lnk_test", Version: "test", Encoders: []string{"libx264"},
			Token: func(context.Context) (string, error) { return "node-token-test", nil },
			Here: func() []Place {
				if !on.Load() {
					return nil
				}
				return []Place{{ID: "home", Platform: "custom", Server: hereServer, Key: hereKey}}
			},
			Sender: Options{FFmpeg: ff, AllowPrivate: true, Backoff: quickBackoff,
				spawned: func(a []string) { mu.Lock(); spawned = append(spawned, strings.Join(a, " ")); mu.Unlock() }}})
	}()
	defer func() { cancel(); <-done }()

	waitFor(t, "both outputs live, reported with the time they sent", 40*time.Second, func() bool {
		l := c.last()
		return l["out_sealed"].State == "live" && l["out_sealed"].OutMS > 0 && l["out_here"].State == "live" && l["out_here"].OutMS > 0
	})
	if l := c.last(); l["out_wrong"].State != "failed" || l["out_wrong"].LastError != "the place's key was not sealed to this run" {
		t.Fatalf("a key sealed to another run opens nowhere, and fails alone: %+v", l["out_wrong"])
	}
	c.mu.Lock()
	reg := string(c.register)
	if c.runKey.D != "" || c.runKey.Crv != "P-256" || c.runKey.X == "" || strings.Contains(reg, hereKey) || strings.Contains(reg, hereServer) ||
		!strings.Contains(reg, `"here":[{"name":"home","platform":"custom"}]`) {
		t.Fatalf("register sends the run's public key and only the names of the places kept here: %s", reg)
	}
	if n := len(c.reports); n < 3 {
		t.Fatalf("progress every report_ms: %d reports", n)
	}
	c.stale = []string{"out_sealed"}
	c.mu.Unlock()
	select {
	case <-sealedEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("a 409 stale epoch stops that output at once")
	}
	time.Sleep(time.Second) // the outputs answer still names epoch 7: it must not start again
	if l := c.last(); l["out_sealed"].State != "" || l["out_here"].State != "live" {
		t.Fatalf("after the 409 only the stale output is gone: %+v", l)
	}
	select {
	case <-hereEnded:
		t.Fatal("the other output never notices")
	default:
	}

	on.Store(false) // the person turns the place off on this machine
	select {
	case <-hereEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("a place turned off here stops")
	}
	waitFor(t, "the place is given back with /stop", 3*time.Second, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.stops) == 1 && c.stops[0]["output_id"] == "out_here" && c.stops[0]["epoch"] == float64(2) && c.stops[0]["reason"] == "turned off on this machine"
	})
	mu.Lock()
	defer mu.Unlock()
	for _, line := range spawned {
		if strings.Contains(line, sealedKey) || strings.Contains(line, hereKey) {
			t.Fatalf("a key reached ffmpeg's command line: %s", line)
		}
	}
}

func TestTheFeedMustBeOpenVibesAndCannotOpenAFile(t *testing.T) {
	base, _ := url.Parse("https://openre.stream")
	w := &ownWorker{base: base}
	for _, bad := range []string{"file:///etc/passwd", "rtmp://evil.example/live", "rtmp://openre.stream.evil.example/x",
		"https://ingest.openre.stream/feed.m3u8", "rtmp://u:p@ingest.openre.stream/x", "concat:/etc/passwd|/etc/hosts"} {
		if _, err := w.source(bad); err == nil {
			t.Errorf("%s was taken as a feed", bad)
		}
	}
	src, err := w.source("rtmps://ingest.openre.stream/feed/run_1")
	if err != nil || strings.Join(src.Input, " ") != "-protocol_whitelist rtmps,rtmp,tcp,tls" {
		t.Fatalf("an OpenVibe feed is read with only its protocols: %+v %v", src, err)
	}
	if err := RunOwn(context.Background(), OwnOptions{Base: "http://openre.stream"}); err == nil {
		t.Fatal("the coordinator is https (plain http only on this machine, for tests)")
	}
}

// wayA is a run of way A with two live outputs, one sealed and one kept here, each sending to a platform that says
// when its stream ended.
type wayA struct {
	c            *coordinator
	sealed, here <-chan struct{}
	holding      chan time.Time // the moment a held request came in
	release      chan struct{}
	armed        atomic.Bool
}

// startWayA runs way A until both outputs are live. The next request whose path ends in hold, once armed, is kept
// back until release is closed or at most holdFor has gone by.
func startWayA(t *testing.T, reportMS int64, hold string, holdFor time.Duration) *wayA {
	t.Helper()
	ff, clip := testClip(t)
	sealedKey, hereKey := "fake-sealed-key-3", "fake-here-key-44"
	sealedServer, sealedEnded := fakePlatform(t, ff, sealedKey)
	hereServer, hereEnded := fakePlatform(t, ff, hereKey)
	a := &wayA{sealed: sealedEnded, here: hereEnded, holding: make(chan time.Time, 1), release: make(chan struct{})}
	a.c = &coordinator{feed: fakeFeed(t, ff, clip), reported: make(chan progressBody, 64), reportMS: reportMS}
	a.c.outputs = func(k lockeropen.JWK) []map[string]any {
		return []map[string]any{
			{"output_id": "out_sealed", "epoch": 7, "desired": "run", "order": 0, "platform": "custom", "name": "Sealed",
				"sealed": seal(t, k, "row_1", sealedServer, sealedKey)},
			{"output_id": "out_here", "epoch": 2, "desired": "run", "order": 1, "platform": "custom", "name": "home", "keys_here": true},
		}
	}
	a.c.hold = func(path string) bool {
		if strings.HasSuffix(path, "/"+hold) && a.armed.CompareAndSwap(true, false) {
			a.holding <- time.Now()
			select {
			case <-a.release:
			case <-time.After(holdFor):
			}
			return true
		}
		return false
	}
	srv := httptest.NewServer(a.c)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Machine: "lnk_test", Version: "test", Encoders: []string{"libx264"},
			Token:  func(context.Context) (string, error) { return "node-token-test", nil },
			Here:   func() []Place { return []Place{{ID: "home", Platform: "custom", Server: hereServer, Key: hereKey}} },
			Sender: Options{FFmpeg: ff, AllowPrivate: true, Backoff: quickBackoff}})
	}()
	t.Cleanup(func() {
		a.releaseOnce()
		cancel()
		<-done
		srv.Close()
	})
	a.next(t, "both outputs live", 40*time.Second, func(p progressBody) bool {
		l := byID(p)
		return l["out_sealed"].State == "live" && l["out_sealed"].OutMS > 0 && l["out_here"].State == "live" && l["out_here"].OutMS > 0
	})
	return a
}

func (a *wayA) releaseOnce() {
	select {
	case <-a.release:
	default:
		close(a.release)
	}
}

// next reads progress reports as they come until one is ok.
func (a *wayA) next(t *testing.T, what string, d time.Duration, ok func(progressBody) bool) {
	t.Helper()
	end := time.After(d)
	for {
		select {
		case p := <-a.c.reported:
			if ok(p) {
				return
			}
		case <-end:
			t.Fatalf("waited %s for: %s", d, what)
		}
	}
}

func byID(p progressBody) map[string]OutputState {
	m := map[string]OutputState{}
	for _, o := range p.Outputs {
		m[o.OutputID] = o
	}
	return m
}

// The lease (3000 ms here) runs out on its own timer while a request is still waiting for its answer: both outputs
// stop before the answer comes, the late answer neither restarts them nor stretches the lease, and they start again
// only from an outputs answer after a fresh good report (docs/restream.md, "The epoch rule"). With report_ms 2000,
// more than half the lease, the lease is still 3000 ms from the last answered report: Link reports sooner instead.
func TestWayAStopsEveryOutputWhenTheLeaseRunsOutDuringARequest(t *testing.T) {
	for _, report := range []int64{200, 2000} {
		for _, hold := range []string{"outputs", "progress"} {
			t.Run(fmt.Sprintf("report_ms=%d/%s", report, hold), func(t *testing.T) { leaseRunsOutDuring(t, report, hold) })
		}
	}
}

func leaseRunsOutDuring(t *testing.T, report int64, hold string) {
	a := startWayA(t, report, hold, 4*time.Second)
	for len(a.c.reported) > 0 {
		<-a.c.reported
	}
	a.armed.Store(true)
	select {
	case <-a.holding:
	case <-time.After(5 * time.Second):
		t.Fatal("the held request never came")
	}
	a.c.mu.Lock()
	sent := a.c.progressAt // the last answered report was sent no later than this
	a.c.mu.Unlock()
	// 3000 ms from that send the outputs are cancelled; their ffmpeg and the platform's take a moment to notice.
	before := time.After(time.Until(sent.Add(3000*time.Millisecond + 700*time.Millisecond)))
	for name, ended := range map[string]<-chan struct{}{"the sealed output": a.sealed, "the output kept here": a.here} {
		select {
		case <-ended:
		case <-before:
			t.Fatalf("%s still streamed 3000 ms after the last answered report (report_ms %d, %s held)", name, report, hold)
		}
	}
	a.releaseOnce()
	held := hold == "progress" // the held report itself arrives now, with what ran before the lease ran out
	a.next(t, "a report after the late answer", 5*time.Second, func(p progressBody) bool {
		if held {
			held = false
			return false
		}
		if len(p.Outputs) != 0 {
			t.Fatalf("the late %s answer started outputs again or kept them: %+v", hold, p.Outputs)
		}
		return true
	})
	a.next(t, "the outputs start again from a fresh answer", 10*time.Second, func(p progressBody) bool {
		l := byID(p)
		return l["out_sealed"].Epoch == 7 && l["out_here"].Epoch == 2
	})
}

// The control: an answer 200 ms late, well inside the lease, stops nothing.
func TestWayAKeepsItsOutputsThroughASlowAnswerInsideTheLease(t *testing.T) {
	a := startWayA(t, 200, "outputs", 200*time.Millisecond)
	a.armed.Store(true)
	select {
	case <-a.holding:
	case <-time.After(5 * time.Second):
		t.Fatal("the held request never came")
	}
	n := 0
	a.next(t, "three reports after the slow answer", 10*time.Second, func(p progressBody) bool {
		l := byID(p)
		if l["out_sealed"].State != "live" || l["out_here"].State != "live" {
			t.Fatalf("a 200 ms late answer stopped an output: %+v", p.Outputs)
		}
		n++
		return n == 3
	})
	for name, ended := range map[string]<-chan struct{}{"the sealed output": a.sealed, "the output kept here": a.here} {
		select {
		case <-ended:
			t.Fatalf("%s stopped over a 200 ms late answer", name)
		default:
		}
	}
}

// A short grant: lease_ms 3000 with report_ms 2000 or 200. The lease this machine keeps is the one granted, 3000 ms
// from the send of the last answered report, never stretched to fit the report interval; the report interval is cut
// to fit the lease instead. A lease too short to renew is refused. (docs/restream.md, register.)
func TestWayAShortGrantKeepsTheGrantedLease(t *testing.T) {
	for _, tc := range []struct{ lease, report, wantLease, wantReport int64 }{
		{3000, 2000, 3000, 1500}, {3000, 200, 3000, 200}, {3000, 1499, 3000, 1499}, {3000, 1500, 3000, 1500},
		{3000, 1501, 3000, 1500}, {400, 5000, 400, 200}, {3_600_000, 0, 600_000, 5000},
	} {
		lease, report, err := grant(tc.lease, tc.report)
		if err != nil || lease != time.Duration(tc.wantLease)*time.Millisecond || report != time.Duration(tc.wantReport)*time.Millisecond {
			t.Errorf("grant %d/%d: this machine keeps lease %s, reports every %s (%v); want %d/%d ms",
				tc.lease, tc.report, lease, report, err, tc.wantLease, tc.wantReport)
		}
	}
	if _, _, err := grant(399, 200); err == nil {
		t.Error("a lease under 400 ms cannot be renewed every 200 ms: refused")
	}

	for _, report := range []int64{2000, 200} {
		t.Run(fmt.Sprintf("3000/%d", report), func(t *testing.T) {
			c := &coordinator{reportMS: report, outputs: func(lockeropen.JWK) []map[string]any { return nil }}
			srv := httptest.NewServer(c)
			defer srv.Close()
			base, _ := url.Parse(srv.URL)
			w := &ownWorker{opt: OwnOptions{Machine: "lnk_test", Version: "test", HTTP: srv.Client(),
				Token: func(context.Context) (string, error) { return "node-token-test", nil }, Here: func() []Place { return nil }},
				base: base}
			if err := w.register(context.Background()); err != nil {
				t.Fatal(err)
			}
			if w.lease != 3000*time.Millisecond || w.report > w.lease/2 {
				t.Fatalf("granted 3000/%d: this machine keeps lease %s and reports every %s", report, w.lease, w.report)
			}
			ms := time.Millisecond

			// Sent 3001 ms ago and never renewed: over now, whatever the report interval.
			l := newLease(context.Background(), w.lease, time.Now().Add(-3001*ms))
			if l.live(l.mark()) != nil {
				t.Fatal("3001 ms after the last answered send the outputs still had a live context")
			}
			l.stop()

			// Sent 2900 ms ago: live now, and cancelled by its own timer at 3000 ms.
			sent := time.Now().Add(-2900 * ms)
			l = newLease(context.Background(), w.lease, sent)
			ctx := l.live(l.mark())
			if ctx == nil {
				t.Fatal("2900 ms after the last answered send the lease is still held")
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Until(sent.Add(3100 * ms))):
				t.Fatal("the outputs' context was not cancelled 3000 ms after the last answered send")
			}
			if since := time.Since(sent); since < 2990*ms {
				t.Fatalf("the lease ran out early, at %s", since)
			}
			l.stop()

			// A timely renewal: the report sent now keeps the lease past the old end, to 3000 ms after it.
			sent = time.Now().Add(-2900 * ms)
			l = newLease(context.Background(), w.lease, sent)
			ctx = l.live(l.mark())
			m := l.mark()
			l.renew(m)
			select {
			case <-ctx.Done():
			case <-time.After(time.Until(m.at.Add(3100 * ms))):
				t.Fatal("a renewed lease never ran out")
			}
			if since := time.Since(m.at); since < 2990*ms {
				t.Fatalf("a timely renewal still let the lease run out at %s after it (%s after the first send)", since, time.Since(sent))
			}
			l.stop()
		})
	}
}

func TestWayARefusesARegisterThatGrantsNoLease(t *testing.T) {
	for _, answer := range []string{`{"worker_id":"row_1","generation":3,"report_ms":200}`,
		`{"worker_id":"row_1","generation":3,"lease_ms":0,"report_ms":200}`,
		`{"worker_id":"row_1","generation":3,"lease_ms":-1,"report_ms":200}`} {
		var after atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/own-workers/register" {
				_, _ = w.Write([]byte(answer))
				return
			}
			after.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := RunOwn(ctx, OwnOptions{Base: srv.URL, Machine: "lnk_test", Version: "test",
			Token: func(context.Context) (string, error) { return "node-token-test", nil }})
		cancel()
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), "no restream lease") || after.Load() != 0 {
			t.Errorf("register answered %s: the run went on (%v, %d requests after it); no lease granted is no lease, not one made up",
				answer, err, after.Load())
		}
	}
}

func TestWayATellsOpenVibeOfAPlaceTurnedOnHereWhileItRuns(t *testing.T) {
	c := &coordinator{outputs: func(lockeropen.JWK) []map[string]any { return nil }, reported: make(chan progressBody, 64)}
	srv := httptest.NewServer(c)
	defer srv.Close()
	var on atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Machine: "lnk_test", Version: "test",
			Token: func(context.Context) (string, error) { return "node-token-test", nil },
			Here: func() []Place {
				if !on.Load() {
					return nil
				}
				return []Place{{ID: "Late", Platform: "kick", Server: "rtmps://ingest.example/app", Key: "fake-late-key"}}
			}})
	}()
	defer func() { cancel(); <-done }()
	a := &wayA{c: c}
	a.next(t, "a first report, with no place kept here", 5*time.Second, func(p progressBody) bool { return p.Here != nil && len(p.Here) == 0 })
	on.Store(true) // restream on Late, or restream add Late, while start runs
	a.next(t, "the next reports name the place turned on here (name and platform only)", 3*time.Second, func(p progressBody) bool {
		return len(p.Here) == 1 && p.Here[0]["name"] == "Late" && p.Here[0]["platform"] == "kick" && len(p.Here[0]) == 2
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.reports {
		if b, _ := json.Marshal(r); strings.Contains(string(b), "fake-late-key") || strings.Contains(string(b), "ingest.example") {
			t.Fatalf("a report carried a place's key or server: %s", b)
		}
	}
}

func TestWayARestartsAPlaceWhoseKeyWasReplacedHere(t *testing.T) {
	ff, clip := testClip(t)
	oldServer, oldEnded := fakePlatform(t, ff, "fake-old-key-aaaa")
	newServer, newEnded := fakePlatform(t, ff, "fake-new-key-bbbbbb")
	c := &coordinator{feed: fakeFeed(t, ff, clip), reported: make(chan progressBody, 256)}
	c.outputs = func(lockeropen.JWK) []map[string]any {
		return []map[string]any{{"output_id": "out_here", "epoch": 2, "desired": "run", "platform": "custom", "name": "home", "keys_here": true}}
	}
	srv := httptest.NewServer(c)
	defer srv.Close()
	var replaced atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Machine: "lnk_test", Version: "test", Encoders: []string{"libx264"},
			Token: func(context.Context) (string, error) { return "node-token-test", nil },
			Here: func() []Place {
				if replaced.Load() { // restream add home --server <new> with the new key on stdin, while start runs
					return []Place{{ID: "home", Platform: "custom", Server: newServer, Key: "fake-new-key-bbbbbb"}}
				}
				return []Place{{ID: "home", Platform: "custom", Server: oldServer, Key: "fake-old-key-aaaa"}}
			},
			Sender: Options{FFmpeg: ff, AllowPrivate: true, Backoff: quickBackoff}})
	}()
	defer func() { cancel(); <-done }()
	a := &wayA{c: c}
	a.next(t, "the place live with its first key", 40*time.Second, func(p progressBody) bool {
		o := byID(p)["out_here"]
		return o.State == "live" && o.OutMS > 0
	})
	replaced.Store(true)
	select {
	case <-oldEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("5 s after its key and server were replaced here, the place still sent with the old ones")
	}
	a.next(t, "a report without the old send", 5*time.Second, func(p progressBody) bool { return byID(p)["out_here"].State == "" })
	a.next(t, "the place live again, with the new key at the new server", 40*time.Second, func(p progressBody) bool {
		o := byID(p)["out_here"]
		return o.State == "live" && o.OutMS > 0 && o.Epoch == 2
	})
	select {
	case <-newEnded:
		t.Fatal("the new server lost its stream")
	default:
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.stops) != 0 {
		t.Fatalf("a replaced key is not a place turned off: nothing is given back: %v", c.stops)
	}
}
