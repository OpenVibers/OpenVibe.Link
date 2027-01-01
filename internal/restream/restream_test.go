package restream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	for _, p := range []Place{{Server: "http://ingest.example:9000", Key: "k"}, {Server: "rtmp://u:p@ingest.example/live", Key: "k"}, {Server: "rtmp://ingest.example/live"}} {
		if _, err := s.check(context.Background(), p); err == nil || err == errRefused {
			t.Errorf("%+v: %v, want a plain refusal", p, err)
		}
	}
}

// rtmpChunks frames one message as RTMP does: a full header on chunk stream id, then a one-byte header before every
// further size bytes of it.
func rtmpChunks(id, typ byte, msg []byte, size int) []byte {
	out := []byte{id, 0, 0, 0, byte(len(msg) >> 16), byte(len(msg) >> 8), byte(len(msg)), typ, 1, 0, 0, 0}
	for i := 0; i < len(msg); i += size {
		if i > 0 {
			out = append(out, 0xc0|id)
		}
		out = append(out, msg[i:min(i+size, len(msg))]...)
	}
	return out
}

// amfCommand is an AMF0 command the way ffmpeg writes publish: its name, a number, a null, then strings.
func amfCommand(name string, args ...string) []byte {
	out := []byte{2, 0, byte(len(name))}
	out = append(append(out, name...), 0, 0x40, 0x10, 0, 0, 0, 0, 0, 0, 5)
	for _, a := range args {
		out = append(append(out, 2, byte(len(a)>>8), byte(len(a))), a...)
	}
	return out
}

// unchunk reads the payloads of messages back out of bytes framed by rtmpChunks.
func unchunk(b []byte, size int) []byte {
	var out []byte
	for len(b) >= 12 {
		n := int(b[4])<<16 | int(b[5])<<8 | int(b[6])
		b = b[12:]
		for i := 0; i < n; i += size {
			if i > 0 {
				b = b[1:]
			}
			k := min(size, n-i)
			out, b = append(out, b[:k]...), b[k:]
		}
	}
	return out
}

// A key longer than about 100 bytes (Facebook's and Instagram's often are) does not fit in RTMP's first chunk of 128
// bytes, so ffmpeg splits publish with a chunk header inside the stand-in: before, the relay looked for the stand-in
// in the raw bytes, never found it, and the platform was sent the stand-in instead of the key.
func TestTheRelayFindsAKeySplitOverTwoChunks(t *testing.T) {
	handshake := bytes.Repeat([]byte{'x'}, 3073)
	for _, n := range []int{110, 300} {
		ph, key := placeholder(n), bytes.Repeat([]byte{'K'}, n)
		copy(handshake[100:], ph[:20]) // random handshake bytes are never touched
		publish := amfCommand("publish", string(ph), "live")
		msgs := append(rtmpChunks(3, 20, amfCommand("releaseStream", string(ph)), 128), rtmpChunks(3, 20, publish, 128)...)
		in := append(append([]byte(nil), handshake...), msgs...)
		// After a chunk size of 4096 (ffmpeg's own, or another sender's), one chunk holds the whole command.
		in = append(in, rtmpChunks(2, 1, []byte{0, 0, 0x10, 0}, 128)...)
		in = append(in, rtmpChunks(3, 20, publish, 4096)...)
		var out bytes.Buffer
		if err := swapCopy(&out, bytes.NewReader(in), ph, key); err != io.EOF {
			t.Fatal(err)
		}
		got := out.Bytes()
		if len(got) != len(in) || !bytes.Equal(got[:3073], handshake) {
			t.Fatalf("n=%d: every chunk keeps its size and the handshake is untouched", n)
		}
		if bytes.Contains(got[3073:], ph) || bytes.Count(unchunk(got[3073:3073+len(msgs)], 128), key) != 2 {
			t.Fatalf("n=%d: the platform must get the key in releaseStream and publish, not the stand-in", n)
		}
		if tail := got[len(got)-len(publish)-12:]; !bytes.Contains(tail, key) {
			t.Fatalf("n=%d: the key is swapped in after a new chunk size too", n)
		}
	}
}

// A command whose last chunk has come is passed on at once, and so is a picture that is still coming; only a command
// that is not whole yet waits for the rest of it.
func TestTheRelaySwapsTheKeyInAfterTheHandshakeWithoutHoldingACommand(t *testing.T) {
	ph, key := []byte("abcdefgh12"), []byte("live_SECRE")
	handshake := bytes.Repeat([]byte{'x'}, 3073)
	copy(handshake[100:], ph) // random handshake bytes are never touched
	src, feed := io.Pipe()
	var mu sync.Mutex
	var out bytes.Buffer
	got := make(chan struct{}, 64)
	w := writerFunc(func(b []byte) (int, error) {
		mu.Lock()
		out.Write(b)
		mu.Unlock()
		got <- struct{}{}
		return len(b), nil
	})
	go func() { _ = swapCopy(w, src, ph, key) }()
	waitFor := func(want []byte, what string) {
		deadline := time.After(5 * time.Second)
		for {
			mu.Lock()
			s := out.Bytes()
			ok := bytes.HasSuffix(s, want)
			mu.Unlock()
			if ok {
				return
			}
			select {
			case <-got:
			case <-deadline:
				t.Fatalf("%s was held back: %q", what, s)
			}
		}
	}
	feed.Write(handshake)
	publish := rtmpChunks(4, 20, amfCommand("publish", string(ph), strings.Repeat("l", 130)), 128)
	feed.Write(publish[:20]) // half a command: held back
	feed.Write(publish[20:])
	waitFor(publish[len(publish)-20:], "a whole command")
	picture := rtmpChunks(6, 9, bytes.Repeat([]byte{7}, 100), 128)
	feed.Write(picture[:40]) // a picture that is still coming
	waitFor(picture[:40], "a picture")
	mu.Lock()
	s := out.Bytes()
	if !bytes.Equal(s[:3073], handshake) || !bytes.Contains(s[3073:], key) || bytes.Contains(s[3073:], ph) {
		t.Fatalf("after the handshake the key must replace the placeholder: %q", s[3073:])
	}
	mu.Unlock()
	feed.Close()
}

// The place's answers reach ffmpeg with the stand-in where the key was: a platform that says "<key> is now published"
// (ffmpeg's own server does) gave ffmpeg the key it must never have.
func TestThePlacesAnswerReachesFFmpegWithoutTheKey(t *testing.T) {
	ph, key := []byte("abcdefgh12"), []byte("live_SECRE")
	status := rtmpChunks(5, 20, amfCommand("onStatus", string(key)+" is now published"), 128)
	s := New(Options{Dial: func(context.Context, string, string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, b) }()
		go func() { _, _ = b.Write(append(bytes.Repeat([]byte{'s'}, 3073), status...)) }()
		return a, nil
	}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port, _, err := s.relay(ctx, s.add("split"), target{host: "ingest.example", addr: "203.0.114.7:1935"}, ph, key, anyone)
	if err != nil {
		t.Fatal(err)
	}
	ff, err := net.Dial("tcp", "127.0.0.1:"+itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer ff.Close()
	_ = ff.SetReadDeadline(time.Now().Add(10 * time.Second))
	got := make([]byte, 3073+len(status))
	if _, err := io.ReadFull(ff, got); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(got, key) || !bytes.Contains(got[3073:], ph) {
		t.Fatalf("ffmpeg read the key from the place: %q", got[3073:])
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
	// The third key is longer than fits in one of RTMP's first chunks (as Facebook's and Instagram's often are).
	keys := []string{"fake-place-one", "fake-place-two-x", "fake-place-three-" + strings.Repeat("x", 93)}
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
		spawned: func(_ context.Context, a []string) { mu.Lock(); spawned = append(spawned, a); mu.Unlock() }})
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
	// What the panel shows: the upload in use is what the three live places take, each about the source's rate, and
	// the snapshot the panel reads holds no key.
	var m Meter
	s.Snapshot(SourceHere, KeysHere, &m, time.Now())
	time.Sleep(1100 * time.Millisecond)
	snap := s.Snapshot(SourceHere, KeysHere, &m, time.Now())
	if snap.UploadKbps <= 0 || snap.QualityKbps != snap.UploadKbps/3 || len(snap.Places) != 4 {
		t.Fatalf("snapshot: %+v", snap)
	}
	dir := t.TempDir()
	if err := WriteSnapshot(dir, snap); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, snapshotFile)); bytes.Contains(b, []byte("fake-place")) {
		t.Fatalf("a key reached the snapshot: %s", b)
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

func TestAFirstResolveThatGetsNoAnswerIsTriedAgain(t *testing.T) {
	var mu sync.Mutex
	asked := map[string]int{}
	resolve := func(_ context.Context, host string) ([]net.IPAddr, error) {
		mu.Lock()
		defer mu.Unlock()
		asked[host]++
		if host == "blip.example" && asked[host] == 1 {
			return nil, &net.DNSError{Err: "server misbehaving", Name: host, IsTemporary: true}
		}
		if host == "never.example" {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.9")}}, nil // refused here: no ffmpeg is needed to see the retry
	}
	s := New(Options{FFmpeg: filepath.Join(t.TempDir(), "no-ffmpeg"), Resolve: resolve,
		Backoff: Backoff{Base: time.Millisecond, Max: 4 * time.Millisecond, RapidCrash: 5 * time.Second, Stable: time.Minute, LiveAck: time.Second, MaxRestarts: 30, RapidGiveUp: 3}})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Run returns once every place has ended by itself.
	if err := s.Run(ctx, Source{URL: "pipe:0"}, []Place{{ID: "blip", Server: "rtmp://blip.example/live", Key: "k"}, {ID: "never", Server: "rtmp://never.example/live", Key: "k"}}); err != nil {
		t.Fatalf("the places did not end by themselves: %v %+v", err, s.States())
	}
	st := s.States()
	if st[0].State != "refused" || st[0].Attempts != 1 || asked["blip.example"] != 2 {
		t.Fatalf("a name server blip at the start is tried again (asked %d times): %+v", asked["blip.example"], st[0])
	}
	if st[1].State != "failed" || st[1].LastError != "the place's name does not resolve (gave up)" || asked["never.example"] != 3 {
		t.Fatalf("a name that never resolves gives up by the quick-failure rule (asked %d times): %+v", asked["never.example"], st[1])
	}
}

// The source is read only while some place is still going: with one place live it keeps being started, and when the
// last place ends by itself it is stopped and waited for, even though the caller's context is still live.
func TestTheSourceStopsWithTheLastPlace(t *testing.T) {
	letGo := make(chan struct{})
	var mu sync.Mutex
	asked := map[string]int{}
	resolve := func(ctx context.Context, host string) ([]net.IPAddr, error) {
		mu.Lock()
		asked[host]++
		n := asked[host]
		mu.Unlock()
		switch {
		case host == "blip.example" && n == 1:
			return nil, &net.DNSError{Err: "server misbehaving", Name: host, IsTemporary: true}
		case host == "never.example":
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		case host == "last.example": // stays going until the test lets it end
			select {
			case <-letGo:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.9")}}, nil // refused here: no ffmpeg is needed
	}
	var s *Sender
	var starts, whileOneLive atomic.Int32
	returned := make(chan struct{})
	verdict := make(chan string, 1)
	var atVerdict int32
	hook := func(ctx context.Context, a []string) {
		if !strings.Contains(strings.Join(a, " "), "-i pipe:0 -map 0:v:0") {
			return // a place's ffmpeg, not the source's
		}
		n := starts.Add(1)
		st := s.States()
		if len(st) != 3 || st[0].State != "refused" || st[1].State != "failed" || st[2].State != "starting" {
			return
		}
		if whileOneLive.Add(1) != 3 {
			return
		}
		// Two places are long over and one is still going: the source kept going. Now the last place ends.
		atVerdict = n
		close(letGo)
		select {
		case <-ctx.Done():
			verdict <- ""
		case <-returned:
			verdict <- "Run returned while its source was still being started"
		}
	}
	s = New(Options{FFmpeg: filepath.Join(t.TempDir(), "no-ffmpeg"), Resolve: resolve, spawned: hook,
		Backoff: Backoff{Base: time.Millisecond, Max: 4 * time.Millisecond, RapidCrash: 5 * time.Second, Stable: time.Minute, LiveAck: time.Second, MaxRestarts: 30, RapidGiveUp: 3}})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var runErr error
	go func() {
		runErr = s.Run(ctx, Source{URL: "pipe:0"}, []Place{{ID: "blip", Server: "rtmp://blip.example/live", Key: "k"},
			{ID: "never", Server: "rtmp://never.example/live", Key: "k"}, {ID: "last", Server: "rtmp://last.example/live", Key: "k"}})
		close(returned)
	}()
	select {
	case msg := <-verdict:
		if msg != "" {
			t.Fatal(msg)
		}
	case <-ctx.Done():
		t.Fatalf("the source was not started again while one place was still going: %d starts, %+v", starts.Load(), s.States())
	}
	<-returned
	if runErr != nil || ctx.Err() != nil {
		t.Fatalf("the places did not end by themselves: %v %+v", runErr, s.States())
	}
	if got := starts.Load(); got != atVerdict {
		t.Fatalf("the source was started again after the last place ended: %d starts, %d when it ended", got, atVerdict)
	}
	if st := s.States(); st[0].State != "refused" || st[1].State != "failed" || st[2].State != "refused" {
		t.Fatalf("after the run: %+v", st)
	}
}

func TestAPartlySetBackoffTakesTheDefaultForEveryRuleLeftOut(t *testing.T) {
	got := New(Options{Backoff: Backoff{Base: time.Second, Max: -time.Second, MaxRestarts: 3}}).opt.Backoff
	want := DefaultBackoff
	want.Base, want.MaxRestarts = time.Second, 3
	if got != want {
		t.Fatalf("a LiveAck of 0 would end every attempt at once: got %+v, want %+v", got, want)
	}
	if got := New(Options{Backoff: Backoff{Base: 5 * time.Minute}}).opt.Backoff; got.Max != 5*time.Minute {
		t.Fatalf("the longest pause is never shorter than the first: %+v", got)
	}
}

// silentPlace takes connections and then never reads or answers, like a platform that hangs after the TCP connect.
func silentPlace(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var held []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range held {
			c.Close()
		}
		mu.Unlock()
	})
	return ln.Addr().String()
}

// The end of an attempt ends its relay, over rtmp and rtmps alike, even while the place never answers: before, the
// relay waited on the place (or its TLS handshake) for ever, so once() never returned, the place hung at "starting"
// and Run never returned after Stop.
func TestARelayEndsWithItsAttemptWhenThePlaceNeverAnswers(t *testing.T) {
	addr := silentPlace(t)
	for _, tlsOn := range []bool{true, false} {
		dialled := make(chan struct{}, 1)
		s := New(Options{Dial: func(context.Context, string, string) (net.Conn, error) {
			defer func() { dialled <- struct{}{} }()
			return net.Dial("tcp", addr)
		}})
		ctx, cancel := context.WithCancel(context.Background())
		port, done, err := s.relay(ctx, s.add("silent"), target{tls: tlsOn, host: "ingest.example", addr: addr}, []byte("ph"), []byte("kk"), anyone)
		if err != nil {
			t.Fatal(err)
		}
		ff, err := net.Dial("tcp", "127.0.0.1:"+itoa(port))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ff.Write(make([]byte, 1537)); err != nil { // ffmpeg's C0 and C1, then it waits for an answer
			t.Fatal(err)
		}
		<-dialled // the relay reached the place, which now says nothing
		cancel()  // the attempt's LiveAck ran out, or Stop
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("tls=%v: an attempt we ended is not the place's doing: %v", tlsOn, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("tls=%v: the relay kept waiting on a place that never answered after its attempt ended", tlsOn)
		}
		ff.Close()
	}
}

// A place that stops reading (live, then it takes nothing more) ends the relay within LiveAck, and ffmpeg's connection
// closes, so the place starts again: before, the relay and ffmpeg both waited for ever and the place stayed "live".
func TestAPlaceThatStopsTakingTheStreamEndsItsRelay(t *testing.T) {
	s := New(Options{Backoff: Backoff{LiveAck: 50 * time.Millisecond},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			a, _ := net.Pipe() // the far end is never read
			return a, nil
		}})
	port, done, err := s.relay(context.Background(), s.add("stalls"), target{host: "ingest.example", addr: "203.0.114.7:1935"}, []byte("ph"), []byte("kk"), anyone)
	if err != nil {
		t.Fatal(err)
	}
	ff, err := net.Dial("tcp", "127.0.0.1:"+itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer ff.Close()
	go func() { _, _ = ff.Write(make([]byte, 64<<10)) }()
	select {
	case err := <-done:
		if err == nil || err.Error() != "the place stopped taking the stream" {
			t.Fatalf("relay ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the relay kept waiting on a place that stopped reading")
	}
	if _, err := ff.Read(make([]byte, 1)); err == nil {
		t.Fatal("ffmpeg's connection stayed open after the place stopped taking the stream")
	}
}

// Through Run, with a stand-in for ffmpeg: a place that never answers over rtmps and one that goes live and then stops
// reading both end their attempt and are tried again by the usual rules, and Stop ends Run.
func TestPlacesThatHangAreTriedAgainAndStopEndsTheRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for ffmpeg is a shell script")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash for the stand-in")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "ffmpeg")
	// A place's ffmpeg: connect to the relay, send C0 and C1, report a frame and write on for ever (until the relay
	// closes). The source's ffmpeg sends nothing.
	script := "#!" + bash + `
last="${@: -1}"
case "$last" in
rtmp://127.0.0.1:*)
  hp="${last#rtmp://}"; hp="${hp%%/*}"
  exec 3<>"/dev/tcp/127.0.0.1/${hp#*:}" || exit 1
  head -c 1537 /dev/zero >&3 || exit 1
  case " $* " in *stalls.example*) echo out_time_us=40000; echo total_size=1537; echo progress=continue; exec cat /dev/zero >&3 ;; esac
  exec cat <&3 >/dev/null ;;
*) exec tail -f /dev/null ;;
esac
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	silent := silentPlace(t)
	var mu sync.Mutex
	spawns := map[string]int{}
	again := make(chan string, 8)
	var s *Sender
	s = New(Options{FFmpeg: fake,
		Resolve: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("203.0.114.7")}}, nil
		},
		Dial: func(_ context.Context, _ string, _ string) (net.Conn, error) { return net.Dial("tcp", silent) },
		Backoff: Backoff{Base: time.Millisecond, Max: 2 * time.Millisecond, RapidCrash: time.Millisecond, Stable: time.Minute,
			LiveAck: 2 * time.Second, MaxRestarts: 1000, RapidGiveUp: 1000},
		spawned: func(_ context.Context, a []string) {
			line := strings.Join(a, " ")
			for i, name := range []string{"silent.example", "stalls.example"} {
				if strings.Contains(line, name) {
					mu.Lock()
					spawns[name]++
					n := spawns[name]
					mu.Unlock()
					if n == 2 { // the first attempt ended and the place is tried again
						again <- s.States()[i].LastError
					}
				}
			}
		}})
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan error, 1)
	go func() {
		returned <- s.Run(ctx, Source{URL: "pipe:0"}, []Place{
			{ID: "silent", Platform: "twitch", Server: "rtmps://silent.example/app", Key: "key-one"},
			{ID: "stalls", Server: "rtmp://stalls.example/live", Key: "key-two"}})
	}()
	want := map[string]bool{"no answer from the place within 2s": true, "the place stopped taking the stream": true}
	for range 2 {
		select {
		case msg := <-again:
			if !want[msg] {
				t.Fatalf("a hung attempt ended with %q: %+v", msg, s.States())
			}
			delete(want, msg)
		case <-time.After(20 * time.Second):
			t.Fatalf("a place that hangs was never tried again: %+v", s.States())
		}
	}
	cancel()
	select {
	case <-returned:
	case <-time.After(20 * time.Second):
		t.Fatalf("Run did not return after Stop: %+v", s.States())
	}
	for _, st := range s.States() {
		if st.State != "stopped" {
			t.Fatalf("after Stop: %+v", st)
		}
	}
}

// A run that is still ending while a newer one has begun on the same Sender (a new list of places, a new epoch)
// writes only its own places: before, its "stopped" went into the newer run's list, and past that list's end it
// panicked, which ends all of Link (its kill switch and its motors' deadman with it).
func TestARunThatEndsLateNeverTouchesANewerRun(t *testing.T) {
	waiting := make(chan struct{}, 3)
	s := New(Options{FFmpeg: filepath.Join(t.TempDir(), "no-ffmpeg"),
		Resolve: func(ctx context.Context, host string) ([]net.IPAddr, error) {
			if host == "newer.example" {
				return []net.IPAddr{{IP: net.ParseIP("192.168.1.9")}}, nil
			}
			waiting <- struct{}{}
			<-ctx.Done() // the older run's places wait until it is stopped
			return nil, ctx.Err()
		}})
	older, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- s.Run(older, Source{URL: "pipe:0"}, []Place{{ID: "a", Server: "rtmp://a.example/live", Key: "k"},
			{ID: "b", Server: "rtmp://b.example/live", Key: "k"}, {ID: "c", Server: "rtmp://c.example/live", Key: "k"}})
	}()
	for range 3 {
		<-waiting
	}
	if err := s.Run(context.Background(), Source{URL: "pipe:0"}, []Place{{ID: "newer", Server: "rtmp://newer.example/live", Key: "k"}}); err != nil {
		t.Fatal(err)
	}
	stop()
	<-done
	if st := s.States(); len(st) != 1 || st[0].Place != "newer" || st[0].State != "refused" {
		t.Fatalf("the older run wrote into the newer one: %+v", st)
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
