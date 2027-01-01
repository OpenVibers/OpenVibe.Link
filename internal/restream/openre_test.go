package restream

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestAgainstTheRealOpenRestream runs way A against OpenRestream itself: OPENRE_DIR names a checkout of it (with its
// node_modules). testdata/openre-boot.js boots its API with its own test helper; Link signs in, gets the one output
// with its key sealed, sends it to a local place with a real ffmpeg, reports it live, loses the lease and is refused.
// OpenRestream names no feed yet, so the feed is a local clip (OwnOptions.feedFor).
func TestAgainstTheRealOpenRestream(t *testing.T) {
	dir := os.Getenv("OPENRE_DIR")
	if dir == "" {
		t.Skip("OPENRE_DIR is not set: the real OpenRestream half was not run (set it to an OpenRestream checkout)")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("OPENRE_DIR is set but node is not installed")
	}
	ff, clip := testClip(t)
	const key = "live_fake_key_from_openrestream"
	server, placeEnded := fakePlatform(t, ff, key)

	boot := exec.Command(node, filepath.Join("testdata", "openre-boot.js"), dir, server, key)
	stdin, _ := boot.StdinPipe()
	stdout, _ := boot.StdoutPipe()
	var stderr safeBuffer
	boot.Stderr = &stderr
	if err := boot.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stdin.Close()
		done := make(chan struct{})
		go func() { _ = boot.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = boot.Process.Kill()
			<-done
		}
		if t.Failed() {
			t.Logf("OpenRestream's stderr:\n%s", stderr.String())
		}
	})
	lines := bufio.NewScanner(stdout)
	if !lines.Scan() {
		t.Fatalf("OpenRestream did not boot:\n%s", stderr.String())
	}
	var ready struct {
		Base, Token string
		LeaseMS     int64 `json:"lease_ms"`
	}
	if err := json.Unmarshal(lines.Bytes(), &ready); err != nil || ready.Base == "" {
		t.Fatalf("boot line %q: %v", lines.Text(), err)
	}
	type row struct {
		Output, Worker, State string
		Epoch                 int64
	}
	var mu sync.Mutex
	var rows []row
	go func() {
		for lines.Scan() {
			var r row
			if json.Unmarshal(lines.Bytes(), &r) == nil {
				mu.Lock()
				rows = append(rows, r)
				mu.Unlock()
			}
		}
	}()
	latest := func() row {
		mu.Lock()
		defer mu.Unlock()
		if len(rows) == 0 {
			return row{}
		}
		return rows[len(rows)-1]
	}

	// Between Link and OpenRestream: a cut that answers nothing useful, and what OpenRestream answered each path.
	target, _ := url.Parse(ready.Base)
	rp := httputil.NewSingleHostReverseProxy(target)
	var cut atomic.Bool
	var seenMu sync.Mutex
	var seen []string // "<status> <path>"
	rp.ModifyResponse = func(r *http.Response) error {
		seenMu.Lock()
		seen = append(seen, itoa(r.StatusCode)+" "+r.Request.URL.Path)
		seenMu.Unlock()
		return nil
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cut.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		rp.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	t.Cleanup(func() {
		if t.Failed() {
			mu.Lock()
			seenMu.Lock()
			t.Logf("OpenRestream's outputs: %+v\nits answers: %v", rows, seen)
			seenMu.Unlock()
			mu.Unlock()
		}
	})
	answered := func(status, prefix, suffix string) bool {
		seenMu.Lock()
		defer seenMu.Unlock()
		for _, s := range seen {
			if strings.HasPrefix(s, status+" "+prefix) && strings.HasSuffix(s, suffix) {
				return true
			}
		}
		return false
	}

	var spawnedMu sync.Mutex
	var spawned []string
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: proxy.URL, Name: "Link test", Version: "test",
			Token: func(context.Context) (string, error) { return ready.Token, nil },
			Sender: Options{FFmpeg: ff, AllowPrivate: true, Backoff: quickBackoff,
				spawned: func(_ context.Context, a []string) {
					spawnedMu.Lock()
					spawned = append(spawned, strings.Join(a, " "))
					spawnedMu.Unlock()
				}},
			feedFor: func(string) (Source, bool) {
				return Source{URL: clip, Input: []string{"-re", "-stream_loop", "-1"}}, true
			}})
	}()
	defer func() { cancel(); <-done }()

	waitFor(t, "OpenRestream has the output live on this machine", 60*time.Second, func() bool {
		select {
		case err := <-done:
			done <- err
			t.Fatalf("the run ended: %v", err)
		default:
		}
		r := latest()
		return r.State == "live" && r.Worker != ""
	})
	first := latest()
	if !answered("201", "/api/v1/own-machine/register", "") || !answered("200", "/api/v1/own-machine/"+first.Worker+"/outputs/"+first.Output, "/report") {
		t.Fatalf("signed in and reported: %v", seen)
	}

	cut.Store(true) // the line goes down: the lease runs out on this machine first
	ended(t, placeEnded, time.Duration(ready.LeaseMS)*time.Millisecond+3*time.Second, "the place stops before the lease ends")
	waitFor(t, "OpenRestream lets the machine go and gives the output a new epoch", 20*time.Second, func() bool {
		r := latest()
		return r.Epoch > first.Epoch && r.Worker != first.Worker
	})
	cut.Store(false)
	waitFor(t, "the old run is refused (404) and signs in again", 20*time.Second, func() bool {
		return answered("404", "/api/v1/own-machine/"+first.Worker+"/", "") && latest().Worker != "" && latest().Worker != first.Worker
	})
	spawnedMu.Lock()
	defer spawnedMu.Unlock()
	for _, line := range spawned {
		if strings.Contains(line, key) || strings.Contains(line, ready.Token) {
			t.Fatalf("a key or the token reached ffmpeg's command line: %s", line)
		}
	}
}
