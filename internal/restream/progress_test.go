package restream

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testdata/ffmpeg6-copy-progress.txt is what ffmpeg 6.1.1 (Ubuntu 24.04) printed on -progress pipe:1 for the place
// command of Sender.once (-c copy to FLV), with a 4 s picture at 285 kbit/s: no frame= and no fps= at all, and its
// first block before any byte was written. An older ffmpeg 6 prints frame=0 and fps=0.00 there instead.
func TestFFmpeg6CopyProgressReportsNoFramesAndIsLiveByTimeAndBytes(t *testing.T) {
	rec, err := os.ReadFile(filepath.Join("testdata", "ffmpeg6-copy-progress.txt"))
	if err != nil {
		t.Fatal(err)
	}
	zeros := strings.ReplaceAll(string(rec), "bitrate=", "frame=0\nfps=0.00\nstream_0_0_q=-1.0\nbitrate=")
	for name, text := range map[string]string{"as recorded": string(rec), "with frame=0 and fps=0.00": zeros} {
		t.Run(name, func(t *testing.T) {
			s := New(Options{})
			at := s.add("Twitch")
			// live is called once, and only after the first block: there out_time_us is past 0, but no byte was sent.
			var lives []State
			readProgress(s, at, strings.NewReader(text), func() { lives = append(lives, s.state(at)) })
			if len(lives) != 1 || lives[0].OutMS != 1532 {
				t.Fatalf("live once, at the first block with bytes sent: %+v", lives)
			}
			st := s.state(at)
			if st.Frame != 0 || st.FPS != 0 || st.OutMS != 4017 || st.Kbps != 285.8 {
				t.Fatalf("the state after the last block: %+v", st)
			}
			out := OutputState{OutputID: "out_1", State: "live", Frame: st.Frame, FPS: st.FPS, OutMS: st.OutMS, Kbps: st.Kbps}
			p := progressReport(out)
			if _, ok := p["frames"]; ok || len(p) != 1 || p["kbps"] != 285.8 {
				t.Fatalf("OpenRestream's progress has the bitrate only, no frames and no fps: %v", p)
			}
			for _, v := range []any{out, st} {
				b, _ := json.Marshal(v)
				if strings.Contains(string(b), `"fps"`) || strings.Contains(string(b), `"frame"`) {
					t.Fatalf("restream status and the panel show no frames and no fps: %s", b)
				}
			}
		})
	}
	// ffmpeg that counts frames (an encode, or ffmpeg 7) still says them.
	if p := progressReport(OutputState{Frame: 300, FPS: 30, Kbps: 6000}); p["frames"] != int64(300) || p["fps"] != 30.0 {
		t.Fatalf("frames and fps when ffmpeg counts them: %v", p)
	}
}
