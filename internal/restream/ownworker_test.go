package restream

import (
	"context"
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

type report struct {
	Output    string
	Epoch     int64          `json:"epoch"`
	State     string         `json:"state"`
	LastError string         `json:"last_error"`
	Progress  map[string]any `json:"progress"`
}

// fakeOpenRestream speaks server/api/own-machines.js (its real half runs in openre_test.go).
type fakeOpenRestream struct {
	ff, clip   string
	mu         sync.Mutex
	sealKeys   []string
	down, gone bool // heartbeats: no answer / 404
	outputs    func(machineKey string) []map[string]any
	reports    []report
	notApplied map[string]bool
	stops      int
	feedAuth   []string
	// grant is {heartbeat_ms, lease_ms} for register: {200, 1500} when nil.
	grant []int64
	// hold, if set, is called before a request is read: it keeps the answer back as a slow network would.
	hold func(path string) bool
	// beats is when each heartbeat came in that was answered without being held: at or after it was sent.
	beats []time.Time
	// lends is the last "lends" this machine told (register or heartbeat; lend.go).
	lends any
	// fits is each heartbeat's `fits`, nil for a heartbeat without one.
	fits []any
}

func (f *fakeOpenRestream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer node-token-test" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	arrived := time.Now()
	f.mu.Lock()
	hold := f.hold
	f.mu.Unlock()
	held := hold != nil && hold(r.URL.Path)
	f.mu.Lock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	if l, ok := body["lends"]; ok {
		f.lends = l
	}
	switch p := r.URL.Path; {
	case p == "/api/v1/own-machine/register":
		k, _ := body["seal_key"].(string)
		f.sealKeys, f.gone = append(f.sealKeys, k), false
		w.WriteHeader(http.StatusCreated)
		grant := f.grant
		if grant == nil {
			grant = []int64{200, 1500}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"machine": map[string]any{"id": "wkr_1", "state": "ready"}, "heartbeat_ms": grant[0], "lease_ms": grant[1]})
	case p == "/api/v1/own-machine/wkr_1/heartbeat":
		if f.down {
			f.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if f.gone {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "openre.machine_not_found"})
			break
		}
		if !held {
			f.beats = append(f.beats, arrived)
		}
		f.fits = append(f.fits, body["fits"])
		_ = json.NewEncoder(w).Encode(map[string]any{"machine": map[string]any{"id": "wkr_1"}, "outputs": f.outputs(f.sealKeys[len(f.sealKeys)-1])})
	case strings.HasPrefix(p, "/api/v1/own-machine/wkr_1/outputs/") && strings.HasSuffix(p, "/report"):
		var rep report
		raw, _ := json.Marshal(body)
		_ = json.Unmarshal(raw, &rep)
		rep.Output = strings.Split(p, "/")[6]
		f.reports = append(f.reports, rep)
		_ = json.NewEncoder(w).Encode(map[string]any{"applied": !f.notApplied[rep.Output]})
	case p == "/api/v1/own-machine/wkr_1/sessions/ses_1/feed":
		f.feedAuth = append(f.feedAuth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "video/x-flv")
		cmd := exec.CommandContext(r.Context(), f.ff, "-hide_banner", "-loglevel", "error", "-re", "-stream_loop", "-1", "-i", f.clip, "-c", "copy", "-f", "flv", "pipe:1")
		cmd.Stdout = flushWriter{w}
		_ = cmd.Run()
		return
	case p == "/api/v1/own-machine/wkr_1/stop":
		f.stops++
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
	f.mu.Unlock()
}

type flushWriter struct{ w http.ResponseWriter }

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	f.w.(http.Flusher).Flush()
	return n, err
}

func (f *fakeOpenRestream) last(output string) report {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.reports) - 1; i >= 0; i-- {
		if f.reports[i].Output == output {
			return f.reports[i]
		}
	}
	return report{}
}

func waitFor(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(d); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited %s for: %s", d, what)
		}
	}
}

func ended(t *testing.T, ch <-chan struct{}, d time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(what)
	}
}

func TestWayASpeaksOpenRestreamsOwnMachines(t *testing.T) {
	ff, clip := testClip(t)
	const key7, key8, keyWrong = "fake-key-epoch-7", "fake-key-epoch-8", "fake-key-wrong-1"
	server7, ended7 := fakePlatform(t, ff, key7)
	server8, ended8 := fakePlatform(t, ff, key8)
	f := &fakeOpenRestream{ff: ff, clip: clip, notApplied: map[string]bool{}}
	var epoch int64 = 7
	f.outputs = func(mk string) []map[string]any {
		server, key := server7, key7
		if epoch == 8 {
			server, key = server8, key8
		}
		ctx := func(id string, e int64) string { return "wkr_1/" + id + "/" + itoa(int(e)) + "/stream_key" }
		return []map[string]any{
			{"id": "out_a", "epoch": epoch, "session_id": "ses_1", "state": "pending", "desired": "run",
				"feed":        "/api/v1/own-machine/wkr_1/sessions/ses_1/feed",
				"destination": map[string]any{"id": "dst_a", "platform": "custom", "name": "Place A", "server_url": server},
				"sealed":      map[string]any{"stream_key": sealTo(t, mk, key, ctx("out_a", epoch)), "srt_passphrase": nil}},
			{"id": "out_wrong", "epoch": 3, "session_id": "ses_1", "desired": "run", "feed": "/api/v1/own-machine/wkr_1/sessions/ses_1/feed",
				"destination": map[string]any{"platform": "custom", "name": "Wrong", "server_url": server7},
				"sealed":      map[string]any{"stream_key": sealTo(t, mk, keyWrong, ctx("out_wrong", 2))}},
		}
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	var mu sync.Mutex
	var spawned []string
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Name: "Home PC", Version: "test",
			Token: func(context.Context) (string, error) { return "node-token-test", nil },
			Sender: Options{FFmpeg: ff, AllowPrivate: true, Backoff: quickBackoff,
				spawned: func(_ context.Context, a []string) {
					mu.Lock()
					spawned = append(spawned, strings.Join(a, " "))
					mu.Unlock()
				}}})
	}()
	stopped := false
	defer func() {
		if !stopped {
			cancel()
			<-done
		}
	}()

	waitFor(t, "out_a live, reported with its bitrate", 40*time.Second, func() bool {
		r := f.last("out_a")
		return r.State == "live" && r.Epoch == 7 && r.Progress["kbps"].(float64) > 0
	})
	if r := f.last("out_wrong"); r.State != "failed" || r.LastError != "the place's key was not sealed to this machine for this run" {
		t.Fatalf("a key sealed for another epoch opens nowhere, and fails alone: %+v", r)
	}
	f.mu.Lock()
	if len(f.sealKeys) != 1 || len(f.sealKeys[0]) != 43 || len(f.feedAuth) == 0 || f.feedAuth[0] != "Bearer node-token-test" {
		t.Fatalf("register sends the run's X25519 key; the feed is pulled with the token in the header: %v %v", f.sealKeys, f.feedAuth)
	}
	f.notApplied["out_a"] = true // epoch 7 is somebody else's now
	mark := len(f.reports)
	f.mu.Unlock()
	ended(t, ended7, 10*time.Second, "a report OpenRestream did not apply (a live one is sent every 5 s) stops that output at once")
	time.Sleep(time.Second) // the heartbeat still names epoch 7: it must not start again
	f.mu.Lock()
	n := 0
	for _, r := range f.reports[mark:] {
		if r.Output == "out_a" && r.Epoch == 7 {
			n++
		}
	}
	f.notApplied["out_a"], epoch = false, 8
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("epoch 7 is reported once more and then never again: %d reports", n)
	}
	waitFor(t, "the new epoch goes live", 40*time.Second, func() bool { r := f.last("out_a"); return r.State == "live" && r.Epoch == 8 })

	f.mu.Lock()
	f.down = true // heartbeats go unanswered: the lease runs out here first
	f.mu.Unlock()
	ended(t, ended8, 5*time.Second, "without an answered heartbeat for most of lease_ms every output stops")
	f.mu.Lock()
	f.down, f.gone = false, true // OpenRestream let the machine go: 404, sign in again
	f.mu.Unlock()
	waitFor(t, "a 404 heartbeat signs in again with a new key", 5*time.Second, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.sealKeys) == 2 && f.sealKeys[1] != f.sealKeys[0]
	})
	cancel()
	<-done
	stopped = true
	f.mu.Lock()
	if f.stops != 1 {
		t.Fatalf("the end of the run says stop: %d", f.stops)
	}
	f.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	for _, line := range spawned {
		if strings.Contains(line, key7) || strings.Contains(line, key8) || strings.Contains(line, "node-token-test") {
			t.Fatalf("a key or the token reached ffmpeg's command line: %s", line)
		}
	}
}

func TestTheFeedIsOnlyThisMachinesOwnRoute(t *testing.T) {
	base, _ := url.Parse("https://openre.stream")
	w := &ownWorker{base: base, id: "wkr_1", opt: OwnOptions{HTTP: http.DefaultClient}}
	for _, bad := range [][2]string{{"/api/v1/own-machine/wkr_2/sessions/ses_1/feed", "ses_1"}, {"/api/v1/own-machine/wkr_1/sessions/ses_2/feed", "ses_1"},
		{"https://evil.example/api/v1/own-machine/wkr_1/sessions/ses_1/feed", "ses_1"}, {"rtmp://openre.stream/live/x", "ses_1"},
		{"/api/v1/own-machine/wkr_1/sessions/../feed", ".."}, {"file:///etc/passwd", "ses_1"}} {
		if _, err := w.pulled(bad[0], bad[1]); err == nil {
			t.Errorf("%s was taken as a feed", bad[0])
		}
	}
	src, err := w.pulled("/api/v1/own-machine/wkr_1/sessions/ses_1/feed", "ses_1")
	if err != nil || src.Open == nil || src.URL != "https://openre.stream/api/v1/own-machine/wkr_1/sessions/ses_1/feed" {
		t.Fatalf("this machine's own route: %+v %v", src, err)
	}
	if err := RunOwn(context.Background(), OwnOptions{Base: "http://openre.stream"}); err == nil {
		t.Fatal("OpenRestream is https (plain http only on this machine, for tests)")
	}
	if wireState("retrying") != "error" || wireState("waiting") != "error" || wireState("refused") != "failed" || wireState("live") != "live" {
		t.Fatal("the sender's states in OpenRestream's words")
	}
}

// placeStart is one place's ffmpeg as it started: for which output, when, and the context it runs under.
type placeStart struct {
	out string
	at  time.Time
	ctx context.Context
}

// wayA is a run of way A with two live outputs, each sending to its own platform that says when its stream ended.
type wayA struct {
	f              *fakeOpenRestream
	endedA, endedB <-chan struct{}
	mu             sync.Mutex
	starts         []placeStart
	armed          atomic.Bool
	holding        chan time.Time // the moment a held request came in
	release        chan struct{}
}

// startWayA runs way A until both outputs are live. The next request whose path ends in "/"+hold, once armed, is
// kept back until release is closed or at most holdFor has gone by.
func startWayA(t *testing.T, hold string, holdFor time.Duration) *wayA {
	t.Helper()
	ff, clip := testClip(t)
	const keyA, keyB = "fake-lease-key-a", "fake-lease-key-bb"
	serverA, endedA := fakePlatform(t, ff, keyA)
	serverB, endedB := fakePlatform(t, ff, keyB)
	a := &wayA{endedA: endedA, endedB: endedB, holding: make(chan time.Time, 1), release: make(chan struct{})}
	a.f = &fakeOpenRestream{ff: ff, clip: clip, notApplied: map[string]bool{}}
	a.f.outputs = func(mk string) []map[string]any {
		out := func(id string, epoch int64, server, key string) map[string]any {
			return map[string]any{"id": id, "epoch": epoch, "session_id": "ses_1", "desired": "run",
				"feed":        "/api/v1/own-machine/wkr_1/sessions/ses_1/feed",
				"destination": map[string]any{"platform": "custom", "name": id, "server_url": server},
				"sealed":      map[string]any{"stream_key": sealTo(t, mk, key, "wkr_1/"+id+"/"+itoa(int(epoch))+"/stream_key")}}
		}
		return []map[string]any{out("out_a", 7, serverA, keyA), out("out_b", 2, serverB, keyB)}
	}
	a.f.hold = func(path string) bool {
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
	srv := httptest.NewServer(a.f)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Name: "Home PC", Version: "test",
			Token: func(context.Context) (string, error) { return "node-token-test", nil },
			Sender: Options{FFmpeg: ff, AllowPrivate: true, Backoff: quickBackoff,
				spawned: func(ctx context.Context, args []string) {
					line := strings.Join(args, " ")
					for id, server := range map[string]string{"out_a": serverA, "out_b": serverB} {
						if strings.Contains(line, "-rtmp_tcurl "+server+" ") {
							a.mu.Lock()
							a.starts = append(a.starts, placeStart{id, time.Now(), ctx})
							a.mu.Unlock()
						}
					}
				}}})
	}()
	t.Cleanup(func() {
		a.releaseOnce()
		cancel()
		<-done
		srv.Close()
	})
	waitFor(t, "both outputs live", 60*time.Second, func() bool {
		return a.f.last("out_a").State == "live" && a.f.last("out_b").State == "live"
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

// latest is the context each output's place ffmpeg runs under now, and how many place ffmpegs started after since.
func (a *wayA) latest(since time.Time) (map[string]context.Context, []placeStart) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now, after := map[string]context.Context{}, []placeStart(nil)
	for _, st := range a.starts {
		now[st.out] = st.ctx
		if st.at.After(since) {
			after = append(after, st)
		}
	}
	return now, after
}

// The lease (1500 ms here, so Link stops at 1100 ms) runs out on its own timer while a heartbeat or a report is held
// longer than the lease: both outputs are stopped before the lease ends, counted from the last answered heartbeat,
// and a late answer never renews it. The outputs start again only from the answer to a heartbeat sent after that
// (docs/restream.md, "The heartbeat is the lease").
func TestWayAStopsEveryOutputWhenTheLeaseRunsOutDuringARequest(t *testing.T) {
	for _, hold := range []string{"heartbeat", "report"} {
		t.Run(hold, func(t *testing.T) {
			a := startWayA(t, hold, 4*time.Second)
			running, _ := a.latest(time.Time{})
			a.armed.Store(true)
			var heldAt time.Time
			select {
			case heldAt = <-a.holding:
			case <-time.After(10 * time.Second):
				t.Fatal("the held request never came")
			}
			a.f.mu.Lock()
			last := a.f.beats[len(a.f.beats)-1] // the last answered heartbeat was sent no later than this
			a.f.mu.Unlock()
			leaseEnds := time.After(time.Until(last.Add(1500 * time.Millisecond)))
			for _, id := range []string{"out_a", "out_b"} {
				select {
				case <-running[id].Done():
				case <-leaseEnds:
					t.Fatalf("%s still ran when the lease ended, 1500 ms after the last answered heartbeat (%s held)", id, hold)
				}
			}
			ended(t, a.endedA, 10*time.Second, "out_a's platform still got the stream")
			ended(t, a.endedB, 10*time.Second, "out_b's platform still got the stream")
			a.releaseOnce() // the late answer comes now
			released := time.Now()
			var fresh time.Time
			waitFor(t, "a heartbeat sent after the late answer", 10*time.Second, func() bool {
				a.f.mu.Lock()
				defer a.f.mu.Unlock()
				for _, b := range a.f.beats {
					if b.After(released) {
						fresh = b
						return true
					}
				}
				return false
			})
			var again []placeStart
			waitFor(t, "both outputs started again", 20*time.Second, func() bool {
				_, again = a.latest(heldAt)
				seen := map[string]bool{}
				for _, st := range again {
					seen[st.out] = true
				}
				return seen["out_a"] && seen["out_b"]
			})
			for _, st := range again {
				if st.at.Before(fresh) {
					t.Fatalf("%s started again from the late %s answer, before a fresh heartbeat was answered", st.out, hold)
				}
			}
		})
	}
}

// A grant is kept: the lease is never longer than OpenRestream granted (only cut, to 10 minutes), and the heartbeat
// is cut to a fifth of the lease instead. A lease too short for that is refused, and so is none at all.
func TestWayAKeepsTheGrantedLeaseAndCutsTheHeartbeatToFit(t *testing.T) {
	ms := time.Millisecond
	for _, tc := range []struct{ heartbeat, lease, wantHeartbeat, wantLease int64 }{
		{2000, 15000, 2000, 15000}, {300, 2500, 300, 2500}, {200, 1500, 200, 1500}, {2000, 3000, 600, 3000},
		{5000, 1000, 200, 1000}, {0, 15000, 2000, 15000}, {0, 3_600_000, 2000, 600_000},
	} {
		heartbeat, lease, err := grant(tc.heartbeat, tc.lease)
		if err != nil || heartbeat != time.Duration(tc.wantHeartbeat)*ms || lease != time.Duration(tc.wantLease)*ms {
			t.Errorf("grant %d/%d: this machine beats every %s and keeps a lease of %s (%v); want %d/%d ms",
				tc.heartbeat, tc.lease, heartbeat, lease, err, tc.wantHeartbeat, tc.wantLease)
		}
	}
	if _, _, err := grant(200, 999); err == nil {
		t.Error("a lease under 1000 ms cannot fit three heartbeats of 200 ms: refused")
	}
	for _, lease := range []int64{0, -1, -3000} {
		if _, _, err := grant(2000, lease); err == nil || !strings.Contains(err.Error(), "no restream lease") {
			t.Errorf("a lease of %d ms is no lease: refused, never made up (%v)", lease, err)
		}
	}

	f := &fakeOpenRestream{grant: []int64{2000, 3000}}
	srv := httptest.NewServer(f)
	base, _ := url.Parse(srv.URL)
	w := &ownWorker{opt: OwnOptions{Version: "test", HTTP: srv.Client(), Token: func(context.Context) (string, error) { return "node-token-test", nil }},
		base: base, s: New(Options{})}
	err := w.register(context.Background())
	srv.Close()
	if err != nil {
		t.Fatal(err)
	}
	if w.lease != 3000*ms || w.heartbeat > w.lease/5 || w.cut > w.lease {
		t.Fatalf("granted 2000/3000: this machine keeps lease %s, beats every %s and stops at %s", w.lease, w.heartbeat, w.cut)
	}
	w.hold.stop()
}

// A sign-in answered without lease_ms (or with 0 or less) ends the run before any output can start: no heartbeat, no
// output, nothing sent on a lease this machine would have made up.
func TestWayARefusesASignInThatGrantsNoLease(t *testing.T) {
	for _, answer := range []string{`{"machine":{"id":"wkr_1"},"heartbeat_ms":200}`,
		`{"machine":{"id":"wkr_1"},"heartbeat_ms":200,"lease_ms":0}`,
		`{"machine":{"id":"wkr_1"},"heartbeat_ms":200,"lease_ms":-1}`} {
		var after atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/own-machine/register" {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(answer))
				return
			}
			after.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := RunOwn(ctx, OwnOptions{Base: srv.URL, Name: "Home PC", Version: "test", HTTP: srv.Client(),
			Token: func(context.Context) (string, error) { return "node-token-test", nil }})
		cancel()
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), "no restream lease") || after.Load() != 0 {
			t.Errorf("sign-in answered %s: the run went on (%v, %d requests after it); no lease granted is no lease, not one made up",
				answer, err, after.Load())
		}
	}
}

// The lease's own timer: over d after the last answered send, whatever the loop waits for; a timely renewal carries
// it to d after the renewal's send; an answer that comes after its own d renews nothing.
func TestTheLeaseRunsOutOnItsOwnTimer(t *testing.T) {
	ms, d := time.Millisecond, 300*time.Millisecond
	l := newLeaseTimer(context.Background(), d, time.Now().Add(-d-ms))
	if l.live(l.mark()) != nil {
		t.Fatal("past its time the lease still gave a live context")
	}
	l.stop()

	sent := time.Now().Add(-d + 100*ms)
	l = newLeaseTimer(context.Background(), d, sent)
	ctx := l.live(l.mark())
	if ctx == nil {
		t.Fatal("inside its time the lease is held")
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Until(sent.Add(d + 200*ms))):
		t.Fatal("the lease's own timer never cancelled the outputs' context")
	}
	if since := time.Since(sent); since < d-5*ms {
		t.Fatalf("the lease ran out early, at %s", since)
	}
	l.stop()

	sent = time.Now().Add(-d + 100*ms)
	l = newLeaseTimer(context.Background(), d, sent)
	ctx = l.live(l.mark())
	m := l.mark()
	l.renew(m)
	select {
	case <-ctx.Done():
	case <-time.After(time.Until(m.at.Add(d + 200*ms))):
		t.Fatal("a renewed lease never ran out")
	}
	if since := time.Since(m.at); since < d-5*ms {
		t.Fatalf("a timely renewal still let the lease run out %s after it", since)
	}

	late := sendMark{ended: l.ends(), at: time.Now().Add(-d - ms)} // sent longer ago than the lease, answered now
	l.renew(late)
	if l.live(late) != nil {
		t.Fatal("a late answer renewed the lease")
	}
	l.stop()
}

// A 502 or 503 while signing in again (OpenRestream being deployed, say) used to end `restream start` for good: it is
// tried again at the next heartbeat, as when OpenRestream cannot be reached.
func TestSigningInAgainIsTriedAgainAfterA5xx(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var regs, beats atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/own-machine/register":
			switch regs.Add(1) {
			case 2:
				w.WriteHeader(http.StatusBadGateway)
				return
			case 3:
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			case 4:
				cancel() // signed in again after both
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"machine": map[string]any{"id": "wkr_1"}, "heartbeat_ms": 200, "lease_ms": 1500})
		case "/api/v1/own-machine/wkr_1/heartbeat":
			if beats.Add(1) == 1 {
				w.WriteHeader(http.StatusNotFound) // let go: sign in again
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"outputs": []any{}})
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	err := RunOwn(ctx, OwnOptions{Base: srv.URL, Token: func(context.Context) (string, error) { return "node-token-test", nil }})
	if err != nil || regs.Load() < 4 {
		t.Fatalf("a 5xx while signing in again must be tried again: %v after %d sign-ins", err, regs.Load())
	}
}

// An answer that is not OpenRestream's (a 200 without `applied`, a heartbeat without `outputs`, from a proxy in the
// way) is no answer. It used to read as "not applied", so the output stopped and its epoch never ran again, and as
// "run nothing", so every output stopped.
func TestAnAnswerThatIsNotOpenRestreamsIsNoAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var beats, reports atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/own-machine/register":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"machine": map[string]any{"id": "wkr_1"}, "heartbeat_ms": 200, "lease_ms": 10000})
		case "/api/v1/own-machine/wkr_1/heartbeat":
			if beats.Add(1) > 1 {
				_, _ = w.Write([]byte("{}"))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"outputs": []any{map[string]any{"id": "out_1", "epoch": 1, "session_id": "ses_1", "desired": "run"}}})
		case "/api/v1/own-machine/wkr_1/outputs/out_1/report":
			if reports.Add(1) == 4 {
				cancel()
			}
			w.WriteHeader(http.StatusOK) // and no body
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	var mu sync.Mutex
	var last []OutputState
	_ = RunOwn(ctx, OwnOptions{Base: srv.URL, Token: func(context.Context) (string, error) { return "node-token-test", nil },
		Status: func(o []OutputState, _ *Sender) { mu.Lock(); last = o; mu.Unlock() }})
	mu.Lock()
	defer mu.Unlock()
	if reports.Load() < 4 || len(last) != 1 || last[0].OutputID != "out_1" {
		t.Fatalf("the output is kept and its report sent again (%d reports): %+v", reports.Load(), last)
	}
}

// The panel's snapshot is what says "sending" (and keeps the upload test from taking the places' upload); one older
// than 15 s says nothing sends. It was written only between OpenRestream's requests, so a report that got no answer
// for 15 s under a longer lease left places live and the panel saying nothing was sent. It is written on its own now.
func TestThePanelsSnapshotIsWrittenWhileARequestWaits(t *testing.T) {
	old := showEvery
	showEvery = 20 * time.Millisecond
	defer func() { showEvery = old }()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	waiting := make(chan time.Time, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/own-machine/register":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"machine": map[string]any{"id": "wkr_1"}, "heartbeat_ms": 200, "lease_ms": 60000})
		case "/api/v1/own-machine/wkr_1/heartbeat":
			_ = json.NewEncoder(w).Encode(map[string]any{"outputs": []any{map[string]any{"id": "out_1", "epoch": 1, "session_id": "ses_1", "desired": "run"}}})
		case "/api/v1/own-machine/wkr_1/outputs/out_1/report":
			select {
			case waiting <- time.Now():
				<-release // a slow OpenRestream: no answer for now
			default:
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"applied": true})
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	var free sync.Once
	defer free.Do(func() { close(release) }) // before the server closes: it waits for the held answer
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Token: func(context.Context) (string, error) { return "node-token-test", nil },
			Status: func(_ []OutputState, s *Sender) {
				_ = WriteSnapshot(dir, s.Snapshot(SourceOpenVibe, KeysSealed, &Meter{}, time.Now()))
			}})
	}()
	var since time.Time
	select {
	case since = <-waiting:
	case <-ctx.Done():
		t.Fatal("no report came")
	}
	waitFor(t, "a snapshot written while the report waits for its answer", 5*time.Second, func() bool {
		snap, ok := ReadSnapshot(dir, time.Now())
		return ok && snap.At.After(since)
	})
	free.Do(func() { close(release) })
	cancel()
	<-done
}

// The person's upload test goes to OpenRestream with the next heartbeat as `fits` (OpenVibe.Live #2333, OpenRestream's
// `{ fits }`: a whole number from 0 to 1000), and a heartbeat before any test says nothing.
func TestTheHeartbeatSaysHowManyPlacesTheUploadTestCarries(t *testing.T) {
	f := &fakeOpenRestream{outputs: func(string) []map[string]any { return nil }}
	srv := httptest.NewServer(f)
	defer srv.Close()
	base, _ := url.Parse(srv.URL)
	n, tested := 0, false
	w := &ownWorker{opt: OwnOptions{Version: "test", HTTP: srv.Client(), Token: func(context.Context) (string, error) { return "node-token-test", nil },
		Fits: func() (int, bool) { return n, tested }}, base: base, s: New(Options{}), outs: map[string]*held{}, sessions: map[string]*session{},
		stale: map[string]int64{}, problems: map[string]OutputState{}, sent: map[string]mark{}}
	if err := w.register(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer w.hold.stop()
	for _, c := range []struct {
		n      int
		tested bool
	}{{0, false}, {3, true}, {0, true}, {5000, true}} {
		n, tested = c.n, c.tested
		if err := w.beat(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []any{nil, 3.0, 0.0, 1000.0}; fmt.Sprint(f.fits) != fmt.Sprint(want) {
		t.Fatalf("each heartbeat's fits: %v, want %v", f.fits, want)
	}
}

// A lent machine that has run an upload test says both in one heartbeat: main's `fits` and the lend's `lends`. Neither
// pushes the other out, and a run with neither still sends no body.
func TestTheHeartbeatSaysTheUploadTestAndTheLendsTogether(t *testing.T) {
	f := &fakeOpenRestream{outputs: func(string) []map[string]any { return nil }}
	srv := httptest.NewServer(f)
	defer srv.Close()
	base, _ := url.Parse(srv.URL)
	var lends []Lend
	w := &ownWorker{opt: OwnOptions{Version: "test", HTTP: srv.Client(), Token: func(context.Context) (string, error) { return "node-token-test", nil },
		Fits:  func() (int, bool) { return 4, true },
		Lends: func() []Lend { return lends }}, base: base, s: New(Options{}), outs: map[string]*held{}, sessions: map[string]*session{},
		stale: map[string]int64{}, problems: map[string]OutputState{}, sent: map[string]mark{}}
	if err := w.register(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer w.hold.stop()
	lends = []Lend{{To: "sam", Places: 2}}
	f.mu.Lock()
	f.lends = nil // what register said; only the heartbeat's counts here
	f.mu.Unlock()
	if err := w.beat(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []any{4.0}; fmt.Sprint(f.fits) != fmt.Sprint(want) {
		t.Fatalf("the heartbeat's fits: %v, want %v", f.fits, want)
	}
	if said := fmt.Sprint(f.lends); !strings.Contains(said, "to:sam") || !strings.Contains(said, "places:2") {
		t.Fatalf("the heartbeat's lends: %v, want sam's lend of 2 places", said)
	}
}
