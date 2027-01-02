package restream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// upright is a heartbeat's destination.shape as OpenRestream's shapeOf sends it, with changes.
func upright(change map[string]any) map[string]any {
	s := map[string]any{"picture": "upright", "fit": "crop", "crop_x": 30, "crop_y": nil, "width": 720, "height": 1280, "fps": 30,
		"video_kbps": 1500, "audio_kbps": 96, "encoder_preset": "ultrafast", "keyframe_frames": 60}
	for k, v := range change {
		s[k] = v
	}
	return s
}

func TestTheHeartbeatsShapeBecomesTheCropBlock(t *testing.T) {
	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	c, err := cropOf(raw(upright(nil)))
	if err != nil || c == nil || *c != (Crop{Shape: "upright", Fit: "crop", X: 0.3, Y: -1, Width: 720, Height: 1280, FPS: 30,
		VideoKbps: 1500, AudioKbps: 96, X264: "ultrafast", GOP: 60}) {
		t.Fatalf("upright, placed at 30 across: %+v %v", c, err)
	}
	if got, want := c.filter(), "crop=w='2*trunc(min(iw,ih*9/16)/2)':h='2*trunc(min(ih,iw*16/9)/2)':x='(iw-ow)*0.3':y='(ih-oh)/2',scale=720:1280,setsar=1"; got != want {
		t.Fatalf("the same filter as OpenRestream's shapeFilter:\n got %s\nwant %s", got, want)
	}
	sq, _ := cropOf(raw(upright(map[string]any{"picture": "square", "width": 1080, "height": 1080, "crop_x": nil, "crop_y": 100})))
	if got, want := sq.filter(), "crop=w='2*trunc(min(iw,ih)/2)':h='2*trunc(min(iw,ih)/2)':x='(iw-ow)*0.5':y='(ih-oh)*1',scale=1080:1080,setsar=1"; got != want {
		t.Fatalf("square at the bottom:\n got %s\nwant %s", got, want)
	}
	bl, _ := cropOf(raw(upright(map[string]any{"fit": "blurred_sides"})))
	if got, want := bl.filter(), "split=2[bg][fg];[bg]scale=46:80:force_original_aspect_ratio=increase,crop=46:80,boxblur=4:2,scale=720:1280[b];"+
		"[fg]scale=720:1280:force_original_aspect_ratio=decrease:force_divisible_by=2[f];[b][f]overlay=(W-w)/2:(H-h)/2,setsar=1"; got != want {
		t.Fatalf("blurred sides from a sixteenth of the size:\n got %s\nwant %s", got, want)
	}
	for _, same := range []json.RawMessage{nil, raw(nil), raw(map[string]any{"picture": "as_is", "width": 1280, "height": 720})} {
		if c, err := cropOf(same); c != nil || err != nil {
			t.Fatalf("%s is the picture as it is: %+v %v", same, c, err)
		}
	}
	for name, bad := range map[string]json.RawMessage{
		"another picture":     raw(upright(map[string]any{"picture": "round"})),
		"another fit":         raw(upright(map[string]any{"fit": "stretch"})),
		"a wide size":         raw(upright(map[string]any{"width": 1280, "height": 720})),
		"a crop outside":      raw(upright(map[string]any{"crop_x": 101})),
		"120 fps":             raw(upright(map[string]any{"fps": 120})),
		"no bitrate":          raw(upright(map[string]any{"video_kbps": 0})),
		"an unknown preset":   raw(upright(map[string]any{"encoder_preset": "placebo"})),
		"a crop of the wrong": raw(upright(map[string]any{"crop_x": "left"})),
	} {
		if c, err := cropOf(bad); c != nil || err == nil {
			t.Errorf("%s is refused, never sent in another shape: %+v", name, c)
		}
	}
}

// marked is a short MPEG-TS clip of a black picture with one white square at (x, y).
func marked(t *testing.T, ff, size, x, y string) string {
	t.Helper()
	clip := filepath.Join(t.TempDir(), "marked.ts")
	if out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i",
		"color=black:size="+size+":rate=10,drawbox=x="+x+":y="+y+":w=100:h=100:color=white:t=fill", "-t", "1",
		"-c:v", "libx264", "-preset", "ultrafast", "-f", "mpegts", clip).CombinedOutput(); err != nil {
		t.Fatalf("make a marked clip: %v %s", err, out)
	}
	return clip
}

func TestTheShapeIsMadeInRealFFmpeg(t *testing.T) {
	ff, _ := testClip(t)
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	wide, tall := marked(t, ff, "1280x720", "100", "300"), marked(t, ff, "720x1280", "300", "1100")
	block := func(change map[string]any) Crop {
		b, _ := json.Marshal(upright(change))
		c, err := cropOf(b)
		if err != nil {
			t.Fatal(err)
		}
		return *c
	}
	for _, tc := range []struct {
		name, src, size string
		c               Crop
		marker          bool
	}{
		{"upright on the left keeps the marker", wide, "720x1280", block(map[string]any{"crop_x": 0}), true},
		{"upright on the right has none", wide, "720x1280", block(map[string]any{"crop_x": 100}), false},
		{"blurred sides keeps the whole picture", wide, "720x1280", block(map[string]any{"crop_x": 100, "fit": "blurred_sides"}), true},
		{"square of an upright source at the bottom keeps it", tall, "720x720", block(map[string]any{"picture": "square", "height": 720, "crop_y": 100}), true},
		{"square at the top has none", tall, "720x720", block(map[string]any{"picture": "square", "height": 720, "crop_y": 0}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, err := os.Open(tc.src)
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			out := filepath.Join(t.TempDir(), "out.ts")
			cmd := exec.Command(ff, New(Options{Threads: 1}).cropArgs(tc.c)...)
			var made, msg bytes.Buffer
			cmd.Stdin, cmd.Stdout, cmd.Stderr = in, &made, &msg
			if err := cmd.Run(); err != nil {
				t.Fatalf("the shape's encode: %v %s", err, msg.String())
			}
			if err := os.WriteFile(out, made.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			size, err := exec.Command(probe, "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=width,height", "-of", "csv=s=x:p=0", out).Output()
			if err != nil || strings.Fields(string(size))[0] != tc.size {
				t.Fatalf("the output is %s: %q %v", tc.size, size, err)
			}
			gray, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-i", out, "-frames:v", "1", "-vf", "format=gray", "-f", "rawvideo", "-").Output()
			if err != nil {
				t.Fatal(err)
			}
			white := 0
			for _, px := range gray {
				if px > 200 {
					white++
				}
			}
			if tc.marker != (white > 500) || (!tc.marker && white != 0) {
				t.Fatalf("marker inside the crop %v: %d white pixels", tc.marker, white)
			}
		})
	}
}

func TestPlacesWithOneShapeShareOneEncode(t *testing.T) {
	ff, clip := testClip(t)
	up, sq := Crop{Shape: "upright", Fit: "crop", X: 0.3, Y: -1, Width: 720, Height: 1280, VideoKbps: 800, AudioKbps: 64, X264: "ultrafast", GOP: 20},
		Crop{Shape: "square", Fit: "crop", X: -1, Y: -1, Width: 720, Height: 720, VideoKbps: 800, AudioKbps: 64, X264: "ultrafast", GOP: 20}
	var places []Place
	logs := map[string]*safeBuffer{}
	for _, id := range []string{"as-is", "up-a", "up-b", "square"} {
		key := "fake-" + id + "-key"
		server, log := platform(t, ff, key)
		p := Place{ID: id, Server: server, Key: key}
		switch id {
		case "up-a", "up-b":
			c := up
			p.Crop = &c
		case "square":
			p.Crop = &sq
		}
		places, logs[id] = append(places, p), log
	}
	var mu sync.Mutex
	var spawned [][]string
	s := New(Options{FFmpeg: ff, AllowPrivate: true, Threads: 1, Backoff: quickBackoff, trialFor: -1,
		spawned: func(_ context.Context, a []string) { mu.Lock(); spawned = append(spawned, a); mu.Unlock() }})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, Source{URL: clip, Input: []string{"-re", "-stream_loop", "-1"}}, places) }()
	waitFor(t, "every place live", 60*time.Second, func() bool {
		states := s.States()
		if len(states) != len(places) {
			return false
		}
		for _, st := range states {
			if st.State != "live" || st.OutMS == 0 {
				return false
			}
		}
		return true
	})
	cancel()
	<-done
	mu.Lock()
	var shapes []string
	for _, a := range spawned {
		if slices.Contains(a, "libx264") {
			shapes = append(shapes, a[slices.Index(a, "-vf")+1])
		}
	}
	mu.Unlock()
	if slices.Sort(shapes); !slices.Equal(shapes, []string{sq.filter(), up.filter()}) {
		t.Fatalf("two places with one shape share one encode, the square has its own: %q", shapes)
	}
	for id, size := range map[string]string{"as-is": "64x36", "up-a": "720x1280", "up-b": "720x1280", "square": "720x720"} {
		if l := logs[id].String(); !strings.Contains(l, "Video: h264") || !strings.Contains(l, size) {
			t.Fatalf("%s gets %s:\n%s", id, size, l)
		}
	}
}

// slowFFmpeg is the real ffmpeg, except that its test encode takes as long as delay says (a sleep, no work).
func slowFFmpeg(t *testing.T, ff, delay string) string {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for ffmpeg")
	}
	p := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\ncase \"$*\" in *testsrc2*) sleep " + delay + "; exit 0;; esac\nexec '" + ff + "' \"$@\"\n"
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// wayAShapes runs the own worker for one plain and one upright output; it returns the fake OpenRestream, the upright
// place's log and every ffmpeg's arguments.
func wayAShapes(t *testing.T, on bool, ff string, trialFor time.Duration) (*fakeOpenRestream, *safeBuffer, func() []string) {
	rff, clip := testClip(t)
	plainServer, _ := fakePlatform(t, rff, "fake-plain-key")
	upServer, upLog := platform(t, rff, "fake-upright-key")
	f := &fakeOpenRestream{ff: rff, clip: clip, notApplied: map[string]bool{}}
	f.outputs = func(mk string) []map[string]any {
		out := func(id, server, key string, shape any) map[string]any {
			return map[string]any{"id": id, "epoch": 1, "session_id": "ses_1", "desired": "run", "feed": "/api/v1/own-machine/wkr_1/sessions/ses_1/feed",
				"destination": map[string]any{"platform": "custom", "name": id, "server_url": server, "shape": shape},
				"sealed":      map[string]any{"stream_key": sealTo(t, mk, key, "wkr_1/"+id+"/1/stream_key")}}
		}
		return []map[string]any{
			out("out_plain", plainServer, "fake-plain-key", map[string]any{"picture": "as_is", "fit": "crop", "width": 1280, "height": 720}),
			out("out_up", upServer, "fake-upright-key", upright(map[string]any{"fps": nil})),
		}
	}
	srv := httptest.NewServer(f)
	var mu sync.Mutex
	var spawned []string
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Name: "Home PC", Version: "test", Shapes: on,
			Token: func(context.Context) (string, error) { return "node-token-test", nil },
			Sender: Options{FFmpeg: ff, AllowPrivate: true, Threads: 1, Backoff: quickBackoff, trialFor: trialFor,
				spawned: func(_ context.Context, a []string) {
					mu.Lock()
					spawned = append(spawned, strings.Join(a, " "))
					mu.Unlock()
				}}})
	}()
	t.Cleanup(func() { cancel(); <-done; srv.Close() })
	return f, upLog, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), spawned...) }
}

func TestWayAMakesTheHeartbeatsShapeOnThisMachine(t *testing.T) {
	ff, _ := testClip(t)
	t.Run("on", func(t *testing.T) {
		f, upLog, spawned := wayAShapes(t, true, slowFFmpeg(t, ff, "0"), 2*time.Second)
		waitFor(t, "both places live", 60*time.Second, func() bool {
			return f.last("out_plain").State == "live" && f.last("out_up").State == "live"
		})
		trials, encodes := 0, 0
		for _, a := range spawned() {
			trials += strings.Count(a, "testsrc2=size=1920x1080:rate=30 -t 2 ")
			if strings.Contains(a, "-i pipe:0 -map 0:v:0 -c:v libx264 -preset ultrafast") && strings.Contains(a, "x='(iw-ow)*0.3'") && !strings.Contains(a, " -r ") {
				encodes++
			}
		}
		if trials != 1 || encodes != 1 {
			t.Fatalf("one short test encode, then the upright encode at the source's rate: %d trials, %d encodes\n%s", trials, encodes, strings.Join(spawned(), "\n"))
		}
		waitFor(t, "the upright place gets 720x1280", 10*time.Second, func() bool { return strings.Contains(upLog.String(), "720x1280") })
	})
	t.Run("off", func(t *testing.T) {
		f, upLog, spawned := wayAShapes(t, false, ff, 0)
		waitFor(t, "both places live", 60*time.Second, func() bool {
			return f.last("out_plain").State == "live" && f.last("out_up").State == "live"
		})
		for _, a := range spawned() {
			if strings.Contains(a, "libx264") || strings.Contains(a, "testsrc2") {
				t.Fatalf("off, nothing is encoded here, as before: %s", a)
			}
		}
		waitFor(t, "the picture as it is", 10*time.Second, func() bool { return strings.Contains(upLog.String(), "64x36") })
	})
}

func TestAMachineTooSlowForTheShapeSaysSoAndThePlainPlaceGoesOn(t *testing.T) {
	ff, _ := testClip(t)
	f, _, spawned := wayAShapes(t, true, slowFFmpeg(t, ff, "1"), 200*time.Millisecond)
	waitFor(t, "the upright place fails in plain words", 30*time.Second, func() bool { return f.last("out_up").State == "failed" })
	if e := f.last("out_up").LastError; !strings.HasPrefix(e, "this machine is too slow to make the upright picture (200ms of it took 1") ||
		!strings.Contains(e, "not sent, rather than sent in another shape") {
		t.Fatalf("the person reads why: %q", e)
	}
	waitFor(t, "the plain place live", 60*time.Second, func() bool { return f.last("out_plain").State == "live" })
	for _, a := range spawned() {
		if strings.Contains(a, "-i pipe:0") && strings.Contains(a, "libx264") {
			t.Fatalf("a shape this machine cannot make in time is never encoded: %s", a)
		}
	}
	var slow tooSlow
	if err := New(Options{FFmpeg: slowFFmpeg(t, ff, "1"), trialFor: 100 * time.Millisecond}).fits(context.Background(), Crop{Shape: "square", Width: 720, Height: 720, X264: "ultrafast", VideoKbps: 800, AudioKbps: 64, GOP: 60}); !errors.As(err, &slow) {
		t.Fatalf("too slow is its own answer: %v", err)
	}
}

// The test encode's own arguments run in the real ffmpeg: it is measured, never refused by ffmpeg.
func TestTheTestEncodeRunsInRealFFmpeg(t *testing.T) {
	ff, _ := testClip(t)
	s := New(Options{FFmpeg: ff, Threads: 1, trialFor: 200 * time.Millisecond})
	for _, fit := range []string{"crop", "blurred_sides"} {
		c := Crop{Shape: "upright", Fit: fit, X: 0.2, Y: -1, Width: 720, Height: 1280, FPS: 30, VideoKbps: 800, AudioKbps: 64, X264: "ultrafast", GOP: 60}
		var slow tooSlow
		if err := s.fits(context.Background(), c); err != nil && !errors.As(err, &slow) {
			t.Fatalf("%s: %v", fit, err)
		}
	}
}

// A place that ends during the test encode leaves no answer for the place waiting on it: that one runs it again.
func TestATestEncodeCutShortIsRunAgainForThePlaceStillWaiting(t *testing.T) {
	ff, _ := testClip(t)
	var mu sync.Mutex
	trials := 0
	s := New(Options{FFmpeg: slowFFmpeg(t, ff, "1"), trialFor: 5 * time.Second,
		spawned: func(context.Context, []string) { mu.Lock(); trials++; mu.Unlock() }})
	c := Crop{Shape: "upright", Fit: "crop", X: -1, Y: -1, Width: 720, Height: 1280, X264: "ultrafast", VideoKbps: 800, AudioKbps: 64, GOP: 60}
	first, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- s.fits(first, c) }()
	waitFor(t, "the first test encode started", 5*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return trials == 1 })
	if err := s.fits(context.Background(), c); err != nil {
		t.Fatalf("the waiting place measures for itself: %v", err)
	}
	if err := <-ran; err == nil {
		t.Fatal("the place that ended has no answer")
	}
	mu.Lock()
	defer mu.Unlock()
	if trials != 2 {
		t.Fatalf("run again once: %d test encodes", trials)
	}
}
