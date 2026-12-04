package video

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A microphone whose ffmpeg runs but sends nothing (2026-12-02: started before the robot's clock was set, it went
// silent when the clock jumped) is killed after MicStall, so Run starts it again.
func TestMicStallRestartsASilentFFmpeg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for ffmpeg")
	}
	old := MicStall
	defer func() { MicStall = old }()
	MicStall = 150 * time.Millisecond
	fake := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := NewMicSource("plughw:CARD=Mic,DEV=0", fake, nil)
	m.PlainFilter = true // the stand-in never lists its filters (mic_motors.go asks a real ffmpeg once, up to 5 s)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	_ = m.runOnce(ctx, m.Device)
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("a silent ffmpeg ran %v; the watchdog stops it after about %v", took, 2*MicStall)
	}
}

func TestMicFilterCutsRumble(t *testing.T) {
	for _, want := range []string{"highpass=f=150:poles=2,highpass=f=150:poles=2", "afftdn", "alimiter"} {
		if !strings.Contains(MicFilter, want) {
			t.Fatalf("MicFilter %q lacks %q", MicFilter, want)
		}
	}
	argv := NewMicSource("x", "", nil).Argv()
	found := false
	for i := range argv {
		if argv[i] == "-af" && i+1 < len(argv) && argv[i+1] == MicFilter {
			found = true
		}
	}
	if !found {
		t.Fatal("the ffmpeg command uses MicFilter")
	}
}
