package restream

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// testClip is a 2 s, 64x36 clip with sound, made by the real ffmpeg.
func testClip(t *testing.T) (ff, clip string) {
	t.Helper()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	clip = filepath.Join(t.TempDir(), "clip.ts")
	if out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=64x36:rate=10",
		"-f", "lavfi", "-i", "sine=r=8000", "-t", "2", "-c:v", "libx264", "-preset", "ultrafast", "-g", "10", "-c:a", "aac", "-f", "mpegts", clip).CombinedOutput(); err != nil {
		t.Fatalf("make a clip: %v %s", err, out)
	}
	return ff, clip
}

var quickBackoff = Backoff{Base: 20 * time.Millisecond, Max: 200 * time.Millisecond, RapidCrash: 5 * time.Second, Stable: time.Minute,
	LiveAck: 20 * time.Second, MaxRestarts: 30, RapidGiveUp: 3}

func TestPlacesWithTheSameNeedShareOneEncode(t *testing.T) {
	ff, clip := testClip(t)
	keys := map[string]string{"as-is": "fake-as-is-key", "low-a": "fake-low-a-key", "low-b": "fake-low-b-key"}
	var places []Place
	logs := map[string]*safeBuffer{}
	for _, id := range []string{"as-is", "low-a", "low-b"} {
		server, log := platform(t, ff, keys[id])
		need := ""
		if id != "as-is" {
			need = "low"
		}
		places, logs[id] = append(places, Place{ID: id, Server: server, Key: keys[id], Need: need}), log
	}
	var mu sync.Mutex
	var spawned [][]string
	s := New(Options{FFmpeg: ff, AllowPrivate: true, Threads: 1, Backoff: quickBackoff,
		spawned: func(_ context.Context, a []string) { mu.Lock(); spawned = append(spawned, a); mu.Unlock() }})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, Source{URL: clip, Input: []string{"-re", "-stream_loop", "-1"}}, places) }()
	deadline := time.Now().Add(40 * time.Second)
	for {
		live := 0
		for _, st := range s.States() {
			if st.State == "live" && st.OutMS > 0 {
				live++
			}
		}
		if live == len(places) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("states: %+v", s.States())
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	<-done

	encodes := 0
	mu.Lock()
	for _, a := range spawned {
		if slices.Contains(a, "libx264") {
			encodes++
			if i := slices.Index(a, "-threads"); i < 0 || a[i+1] != "1" || !slices.Contains(a, "1500k") {
				t.Fatalf("the low encode is OpenRestream's low preset on the threads allowed: %v", a)
			}
		}
	}
	mu.Unlock()
	if encodes != 1 {
		t.Fatalf("two places with the same need share one encode: %d encodes", encodes)
	}
	for id, log := range logs {
		size := "1280x720"
		if id == "as-is" {
			size = "64x36"
		}
		if l := log.String(); !strings.Contains(l, "Video: h264") || !strings.Contains(l, size) {
			t.Fatalf("%s should get %s:\n%s", id, size, l)
		}
	}
}

func TestTheGPUEncodesWhenDeskCheckSaysVAAPI(t *testing.T) {
	gpu := strings.Join(New(Options{Encoder: "vaapi"}).encodeArgs("high"), " ")
	for _, want := range []string{"-vaapi_device /dev/dri/renderD128", "-c:v h264_vaapi", "-b:v 4000k", "pad=1280:720", "format=nv12,hwupload", "-b:a 160k"} {
		if !strings.Contains(gpu, want) {
			t.Errorf("vaapi encode lacks %q: %s", want, gpu)
		}
	}
	if strings.Contains(gpu, "libx264") {
		t.Errorf("the GPU encode runs no libx264: %s", gpu)
	}
	cpu := strings.Join(New(Options{}).encodeArgs("ultra"), " ")
	if !strings.Contains(cpu, "-c:v libx264 -preset veryfast") || !strings.Contains(cpu, "-threads 2") || strings.Contains(cpu, "scale=") {
		t.Errorf("ultra keeps the source's size on libx264, 2 threads by default: %s", cpu)
	}
	if _, err := New(Options{}).check(context.Background(), Place{Server: "rtmp://203.0.114.7/live", Key: "k", Need: "8k"}); err == nil {
		t.Error("a need Link does not know is refused")
	}
}
