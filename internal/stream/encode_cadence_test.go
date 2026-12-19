package stream

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"os/exec"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/video"
)

// Feed finite generated pixels to the real desk encoding recipe, never a machine capture.
// Count the resulting access units rather than just checking for a command-line option.
func TestDeskEncoderKeepsStillHeartbeatAndMotion(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg on this machine")
	}
	for _, tc := range []struct {
		name, pattern   string
		want, secondKey int
	}{
		{"still", "color=c=gray:s=64x48:r=30:d=4", 20, 10},
		{"moving", "nullsrc=s=64x48:r=30:d=4,geq=lum='255*mod(N,2)':cb=128:cr=128", 120, 60},
		{"transition", "nullsrc=s=64x48:r=30:d=4,geq=lum='255*gte(N,60)*mod(N,2)':cb=128:cr=128", 70, 10},
		{"browser-fifo", "", 20, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := Capture{Kind: CaptureTest}
			if tc.pattern == "" {
				capture = Capture{Kind: CaptureBrowser, Pipe: "pipe:0"}
			}
			args, err := Args(ff, capture, EncodeOptions{Width: 64, Height: 48, Still: true})
			if err != nil {
				t.Fatal(err)
			}
			// Replace only the generated capture input. Filter, codec and Annex B output are production.
			for i := range args {
				if tc.pattern != "" && args[i] == "-i" {
					args[i+1] = tc.pattern
					break
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, ff, args...)
			if tc.pattern == "" {
				// The browser supplies five independent JPEGs per second, already at the floor.
				var jpg bytes.Buffer
				if err := jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, 64, 48)), nil); err != nil {
					t.Fatal(err)
				}
				cmd.Stdin = bytes.NewReader(bytes.Repeat(jpg.Bytes(), 20))
			}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			data, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v: %s", err, &stderr)
			}
			count := 0
			var keys []int
			if err := video.AccessUnits(bytes.NewReader(data), func(_ []byte, key bool) {
				if key {
					keys = append(keys, count)
				}
				count++
			}); err != nil {
				t.Fatal(err)
			}
			if count != tc.want || len(keys) != 2 || keys[0] != 0 || keys[1] != tc.secondKey {
				t.Fatalf("four seconds: %d frames, keyframes at %v; want %d frames with keyframes at 0s and 2s", count, keys, tc.want)
			}
		})
	}
}
