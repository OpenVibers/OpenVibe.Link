package restream

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync"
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
}

func (f *fakeOpenRestream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer node-token-test" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch p := r.URL.Path; {
	case p == "/api/v1/own-machine/register":
		k, _ := body["seal_key"].(string)
		f.sealKeys, f.gone = append(f.sealKeys, k), false
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"machine": map[string]any{"id": "wkr_1", "state": "ready"}, "heartbeat_ms": 200, "lease_ms": 1500})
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
