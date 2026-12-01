//go:build !windows

package video

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A camera that hangs (rpicam-vid stuck on the sensor: the process lives, nothing comes out) is killed and started
// again when StallAfter is set (12-01: the owner's robot stream froze and OpenRestream ended it media_stalled).
// Without StallAfter the same child is left alone: a desk stream may be quiet on purpose.
func TestCommandSourceRestartsAHungCamera(t *testing.T) {
	dir := t.TempDir()
	enc, err := NewPCMEncoder(32, 32)
	if err != nil {
		t.Fatal(err)
	}
	h264 := filepath.Join(dir, "one.h264")
	if err := os.WriteFile(h264, enc.Encode(NewFrame(32, 32), true, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	starts := filepath.Join(dir, "starts")
	script := filepath.Join(dir, "camera.sh")
	// Starts, writes two access units (the parser hands one on), then hangs without exiting.
	body := "#!/bin/sh\necho start >> '" + starts + "'\ncat '" + h264 + "' '" + h264 + "'\nexec sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		b, _ := os.ReadFile(starts)
		return strings.Count(string(b), "start")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := &CommandSource{Argv: []string{script}, StallAfter: 300 * time.Millisecond}
	got := make(chan Sample, 16)
	go func() { _ = src.Run(ctx, func(s Sample) { got <- s }) }()
	deadline := time.Now().Add(6 * time.Second)
	for count() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("a hung camera was not started again (%d start(s))", count())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(got) < 2 {
		t.Fatalf("each start should hand on its frame, got %d", len(got))
	}
	cancel()

	// Off by default: the same quiet child keeps running.
	_ = os.Remove(starts)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go func() { _ = (&CommandSource{Argv: []string{script}}).Run(ctx2, func(Sample) {}) }()
	time.Sleep(1500 * time.Millisecond)
	if n := count(); n != 1 {
		t.Fatalf("without StallAfter the child must be left alone, started %d times", n)
	}
}
