package restream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPlacesInsideANetworkAreRefusedUnlessAllowedHere(t *testing.T) {
	resolved := map[string]string{"home.example": "192.168.1.20", "ingest.example": "203.0.114.7"}
	resolve := func(_ context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(resolved[host])}}, nil
	}
	s := New(Options{Resolve: resolve})
	for _, server := range []string{"rtmp://127.0.0.1/live", "rtmp://10.0.0.5/live", "rtmp://169.254.1.1/live", "rtmp://[::1]/live", "rtmp://home.example/live"} {
		if _, err := s.check(context.Background(), Place{Server: server, Key: "k"}); err != errRefused {
			t.Errorf("%s: %v, want refused", server, err)
		}
	}
	tg, err := s.check(context.Background(), Place{Platform: "twitch", Server: "rtmp://ingest.example/app/", Key: "k"})
	if err != nil || !tg.tls || tg.addr != "203.0.114.7:443" || tg.tcURL != "rtmps://ingest.example:443/app" {
		t.Fatalf("public twitch place: %+v %v (want rtmps, pinned to the resolved address)", tg, err)
	}
	if tg, err := s.check(context.Background(), Place{Platform: "kick", Server: "rtmps://ingest.example", Key: "k"}); err != nil || tg.app != "app" {
		t.Fatalf("kick gets its /app: %+v %v", tg, err)
	}
	allowed := New(Options{Resolve: resolve, AllowPrivate: true})
	if tg, err := allowed.check(context.Background(), Place{Server: "rtmp://home.example:1936/live", Key: "k"}); err != nil || tg.addr != "192.168.1.20:1936" {
		t.Fatalf("allowed in the panel: %+v %v", tg, err)
	}
	for _, p := range []Place{{Server: "srt://ingest.example:9000", Key: "k"}, {Server: "rtmp://u:p@ingest.example/live", Key: "k"}, {Server: "rtmp://ingest.example/live"}} {
		if _, err := s.check(context.Background(), p); err == nil || err == errRefused {
			t.Errorf("%+v: %v, want a plain refusal", p, err)
		}
	}
}

func TestTheRelaySwapsTheKeyInAfterTheHandshakeWithoutHoldingACommand(t *testing.T) {
	ph, key := []byte("abcdefgh12"), []byte("live_SECRET")[:10]
	handshake := bytes.Repeat([]byte{'x'}, 3073)
	copy(handshake[100:], ph) // random handshake bytes are never touched
	src, feed := io.Pipe()
	var mu sync.Mutex
	var out bytes.Buffer
	got := make(chan struct{}, 16)
	w := writerFunc(func(b []byte) (int, error) {
		mu.Lock()
		out.Write(b)
		mu.Unlock()
		got <- struct{}{}
		return len(b), nil
	})
	go func() { _ = swapCopy(w, src, ph, key) }()
	feed.Write(handshake)
	feed.Write([]byte("publish\x02\x00\x0aabcde")) // half a placeholder: held back
	feed.Write([]byte("fgh12 then more"))
	feed.Write([]byte("command")) // nothing like a placeholder: must arrive at once
	deadline := time.After(5 * time.Second)
	for {
		mu.Lock()
		s := out.String()
		mu.Unlock()
		if strings.HasSuffix(s, "command") {
			if !strings.Contains(s[3073:], string(key)) || strings.Contains(s[3073:], string(ph)) || !bytes.Equal([]byte(s[:3073]), handshake) {
				t.Fatalf("after the handshake the key must replace the placeholder: %q", s[3073:])
			}
			feed.Close()
			return
		}
		select {
		case <-got:
		case <-deadline:
			t.Fatalf("a command was held back: %q", s)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// platform is a fake platform: a real ffmpeg listening for one RTMP publish on 127.0.0.1, expecting key.
func platform(t *testing.T, ff, key string) (string, *safeBuffer) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	log := &safeBuffer{}
	cmd := exec.Command(ff, "-hide_banner", "-loglevel", "info", "-listen", "1", "-i", "rtmp://127.0.0.1:"+port+"/live/"+key, "-c", "copy", "-f", "null", "-")
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return "rtmp://127.0.0.1:" + port + "/live", log
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *safeBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestOneSourceGoesToEveryPlaceAndAFailingPlaceFailsAlone(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	clip := filepath.Join(t.TempDir(), "clip.ts")
	if out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=64x36:rate=10",
		"-f", "lavfi", "-i", "sine=r=8000", "-t", "2", "-c:v", "libx264", "-preset", "ultrafast", "-g", "10", "-c:a", "aac", "-f", "mpegts", clip).CombinedOutput(); err != nil {
		t.Fatalf("make a clip: %v %s", err, out)
	}
	// A place that takes the connection and closes it at once.
	broken, _ := net.Listen("tcp", "127.0.0.1:0")
	defer broken.Close()
	go func() {
		for {
			c, err := broken.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	keys := []string{"fake-place-one", "fake-place-two-x", "fake-place-three-xy"}
	var places []Place
	var logs []*safeBuffer
	for i, key := range keys {
		server, log := platform(t, ff, key)
		places = append(places, Place{ID: "place" + itoa(i), Server: server, Key: key})
		logs = append(logs, log)
	}
	places = append(places, Place{ID: "broken", Server: "rtmp://" + broken.Addr().String() + "/live", Key: "fake-place-broken"})

	var mu sync.Mutex
	var spawned [][]string
	s := New(Options{FFmpeg: ff, AllowPrivate: true,
		Backoff: Backoff{Base: 20 * time.Millisecond, Max: 200 * time.Millisecond, RapidCrash: 5 * time.Second, Stable: time.Minute, LiveAck: 20 * time.Second, MaxRestarts: 30, RapidGiveUp: 3},
		spawned: func(a []string) { mu.Lock(); spawned = append(spawned, a); mu.Unlock() }})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, Source{URL: clip, Input: []string{"-re", "-stream_loop", "-1"}}, places) }()

	want := map[string]string{"place0": "live", "place1": "live", "place2": "live", "broken": "failed"}
	deadline := time.Now().Add(30 * time.Second)
	for {
		states := s.States()
		ok := len(states) == len(want)
		for _, st := range states {
			ok = ok && st.State == want[st.Place]
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("states: %+v", s.States())
		}
		time.Sleep(100 * time.Millisecond)
	}
	st := s.States()[3]
	if st.Attempts < 2 || st.LastError != "the place closed the connection (gave up)" {
		t.Fatalf("the broken place retries, then gives up by itself: %+v", st)
	}
	cancel()
	<-done

	sources := 0
	mu.Lock()
	for _, a := range spawned {
		line := strings.Join(a, " ")
		for _, k := range append(keys, "fake-place-broken") {
			if strings.Contains(line, k) {
				t.Fatalf("a key reached ffmpeg's command line: %s", line)
			}
		}
		if strings.Contains(line, clip) {
			sources++
		}
	}
	mu.Unlock()
	if sources != 1 || len(spawned) < 1+len(keys)+3 {
		t.Fatalf("the source is read by one ffmpeg (got %d), and each place has its own (%d in all)", sources, len(spawned))
	}
	for i, log := range logs {
		if l := log.String(); strings.Contains(l, "Unexpected stream") || !strings.Contains(l, "Video: h264") {
			t.Fatalf("place%d did not get the picture with its own key:\n%s", i, l)
		}
	}
	for _, st := range s.States() {
		if st.Place != "broken" && (st.State != "stopped" || st.Attempts != 0) {
			t.Fatalf("after the run: %+v", st)
		}
	}
}

// seen is a writer that closes its channel the first time what it waits for has been written to it.
type seen struct {
	mu   sync.Mutex
	b    bytes.Buffer
	want string
	ch   chan struct{}
}

func (s *seen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Write(p)
	if s.ch != nil && strings.Contains(s.b.String(), s.want) {
		close(s.ch)
		s.ch = nil
	}
	return len(p), nil
}

func TestAPlaceWhoseNameDidNotResolveOnceTriesAgain(t *testing.T) {
	ff, clip := testClip(t)
	const key = "fake-dns-key-1234"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	got := &seen{want: "Video: h264", ch: make(chan struct{})}
	gotIt := got.ch
	cmd := exec.Command(ff, "-hide_banner", "-loglevel", "info", "-listen", "1", "-i", "rtmp://127.0.0.1:"+port+"/live/"+key, "-c", "copy", "-f", "null", "-")
	cmd.Stderr = got
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	var lookups atomic.Int32
	resolve := func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host != "ingest.example" || lookups.Add(1) == 1 {
			return nil, errors.New("temporary failure in name resolution") // a passing DNS fault
		}
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}
	s := New(Options{FFmpeg: ff, AllowPrivate: true, Backoff: quickBackoff, Resolve: resolve})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- s.Run(ctx, Source{URL: clip, Input: []string{"-re", "-stream_loop", "-1"}},
			[]Place{{ID: "dns", Server: "rtmp://ingest.example:" + port + "/live", Key: key}})
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-gotIt:
	case <-time.After(30 * time.Second):
		t.Fatalf("one failed lookup failed the place for the whole run: %d lookups, %+v", lookups.Load(), s.States())
	}
	if n := lookups.Load(); n < 2 {
		t.Fatalf("the place was sent to without looking its name up again: %d lookups", n)
	}
}
