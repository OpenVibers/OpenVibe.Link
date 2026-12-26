//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeVAAPI puts an ffmpeg that runs body on PATH and a render device file in place, and writes config.json.
func fakeVAAPI(t *testing.T, body, config string) (home, device string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	device = filepath.Join(bin, "renderD128")
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := vaapiDevice
	vaapiDevice = device
	t.Cleanup(func() { vaapiDevice = old })
	home = shortHome(t)
	if config != "" {
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home, device
}

// Plan 306: `desk check` says VA-API is available only when ffmpeg encoded a test frame with h264_vaapi on the
// render node ov-desk uses, and says which encoder screen.encoder asks for.
func TestDeskCheckSaysAvailableOnlyWhenTheGPUEncodedAFrame(t *testing.T) {
	// The fake ffmpeg succeeds only when asked for what ov-desk's VA-API path needs.
	home, device := fakeVAAPI(t, `case "$*" in *"-vaapi_device `+"$OV_DEV"+` "*"-c:v h264_vaapi -profile:v constrained_baseline -bf 0"*) exit 0;; esac
echo "asked for $*" >&2; exit 1
`, "")
	t.Setenv("OV_DEV", device)
	out, errb, code := cli(t, "desk", "check", "--home", home)
	if code != 0 || !strings.Contains(out, "VA-API H.264: available on "+device+"\n") {
		t.Fatalf("%d %q %q", code, out, errb)
	}
	if !strings.Contains(out, "Encoder:      openh264 (the default)") {
		t.Fatalf("a Link with no screen setting: %q", out)
	}
}

func TestDeskCheckSaysNotAvailableWithTheReason(t *testing.T) {
	home, _ := fakeVAAPI(t, "echo 'Failed to initialise VAAPI connection: -1 (unknown libva error).' >&2\nexit 1\n",
		`{"device_kind": "onboard", "plugins": [], "screen": {"encoder": "vaapi"}}`)
	out, errb, code := cli(t, "desk", "check", "--home", home)
	if code != 0 || !strings.Contains(out, "VA-API H.264: not available (ffmpeg could not encode a test frame: Failed to initialise VAAPI connection") {
		t.Fatalf("%d %q %q", code, out, errb)
	}
	if !strings.Contains(out, "Encoder:      vaapi (screen.encoder in "+filepath.Join(home, "config.json")) {
		t.Fatalf("screen.encoder vaapi: %q", out)
	}

	// No render device: not available, and ffmpeg is never asked.
	vaapiDevice = filepath.Join(t.TempDir(), "renderD128")
	if out, _, _ := cli(t, "desk", "check", "--home", home); !strings.Contains(out, "VA-API H.264: not available (no GPU render device") {
		t.Fatalf("no device: %q", out)
	}
}

// A driver that hangs is "not available" once the probe's time is up, not a check that never answers.
func TestDeskCheckDoesNotWaitForAHungEncoder(t *testing.T) {
	home, _ := fakeVAAPI(t, "sleep 30\n", "")
	old := vaapiProbeTimeout
	vaapiProbeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { vaapiProbeTimeout = old })
	start := time.Now()
	out, _, code := cli(t, "desk", "check", "--home", home)
	if code != 0 || !strings.Contains(out, "VA-API H.264: not available (ffmpeg did not encode a test frame within 300ms)") {
		t.Fatalf("%d %q", code, out)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the check took %s", d)
	}
}

// A config that cannot be read is not reported as the default encoder.
func TestDeskCheckDoesNotCallABadConfigTheDefault(t *testing.T) {
	home, _ := fakeVAAPI(t, "exit 0\n", `{"device_kind": "onboard", "plugins": [], "screen": {"encoder": "nvenc"}}`)
	out, errb, code := cli(t, "desk", "check", "--home", home)
	if code != 1 || strings.Contains(out, "openh264") || !strings.Contains(out, "Encoder:      unknown") || !strings.Contains(errb, `screen.encoder "nvenc"`) {
		t.Fatalf("%d %q %q", code, out, errb)
	}
	if _, _, code := cli(t, "desk", "probe", "--home", home); code != 2 {
		t.Fatal("an unknown desk command was accepted")
	}
}
