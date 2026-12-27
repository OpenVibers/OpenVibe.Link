package video

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type reportLine chan string

func (w reportLine) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "motor denoiser cost") {
		w <- string(p)
	}
	return len(p), nil
}

// The real microphone entry point, with a silent shell stand-in that touches no device.
// No command or packet is sent; the initial mix is zero and the supplied motor state is idle.
func TestIdleDenoiserCaptureReportsOffTimeNotActiveTime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	tool := filepath.Join(t.TempDir(), "fake-ffmpeg")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\ncase \"$*\" in *-filters*) printf '... azmq\\n... arnndn\\n';; *) exec sleep 0.15;; esac\n"), 0755); err != nil {
		t.Fatal(err)
	}
	out := make(reportLine, 1)
	m := NewMicSource("unused", tool, slog.New(slog.NewJSONHandler(out, nil)))
	if err := m.runOnce(context.Background(), "unused"); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-out:
		var r struct {
			Idle struct {
				Off float64 `json:"mix_off_ms"`
				On  float64 `json:"mix_on_ms"`
			} `json:"motor_idle"`
			Active struct {
				Off float64 `json:"mix_off_ms"`
				On  float64 `json:"mix_on_ms"`
			} `json:"motor_command_active"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.Idle.Off <= 0 || r.Idle.On != 0 || r.Active.On != 0 || r.Active.Off != 0 {
			t.Fatalf("idle/off not isolated: %s", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle capture ended without the local denoiser cost report")
	}
}
