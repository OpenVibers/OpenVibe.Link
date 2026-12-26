package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// vaapiDevice is the render node ov-desk opens for -encoder vaapi (its -vaapi-device default); tests replace it.
var vaapiDevice = "/dev/dri/renderD128"

// vaapiProbeTimeout bounds the test encode: a driver that hangs is "not available", never a check that waits forever.
var vaapiProbeTimeout = 15 * time.Second

// vaapiH264 encodes one small frame the way ov-desk's VA-API path does (ffmpeg's h264_vaapi on the render node,
// Constrained Baseline, no B frames), and answers nil only when that frame was encoded. Any failure is the reason.
func vaapiH264(ctx context.Context) error {
	if runtime.GOOS != "linux" {
		return errors.New("VA-API is for Linux")
	}
	f, err := os.OpenFile(vaapiDevice, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("no GPU render device: %w", err)
	}
	f.Close()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		return errors.New("ffmpeg is not installed; ov-desk needs it for the GPU")
	}
	ctx, cancel := context.WithTimeout(ctx, vaapiProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-nostdin", "-loglevel", "error",
		"-vaapi_device", vaapiDevice, "-f", "lavfi", "-i", "color=c=black:s=64x64:r=15:d=0.2",
		"-vf", "format=nv12,hwupload", "-c:v", "h264_vaapi", "-profile:v", "constrained_baseline", "-bf", "0",
		"-frames:v", "1", "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second // a child of ffmpeg holding stderr open does not hold the check
	err = cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("ffmpeg did not encode a test frame within %s", vaapiProbeTimeout)
	}
	if err != nil {
		why := strings.TrimSpace(stderr.String())
		if i := strings.LastIndexByte(why, '\n'); i >= 0 {
			why = why[i+1:]
		}
		if len(why) > 200 {
			why = why[:200]
		}
		if why == "" {
			why = err.Error()
		}
		return fmt.Errorf("ffmpeg could not encode a test frame: %s", why)
	}
	return nil
}

// cmdDeskCheck is `openvibe-link desk check`: whether the GPU can encode the live screen here, and which encoder this
// machine's screen.encoder setting asks ov-desk for. A config that cannot be read is an error, not the default.
func cmdDeskCheck(g *globals, stdout io.Writer) error {
	if err := vaapiH264(context.Background()); err != nil {
		fmt.Fprintf(stdout, "VA-API H.264: not available (%s)\n", err)
	} else {
		fmt.Fprintf(stdout, "VA-API H.264: available on %s\n", vaapiDevice)
	}
	cfg, err := loadConfig(g)
	if err != nil {
		fmt.Fprintln(stdout, "Encoder:      unknown, the config could not be read")
		return err
	}
	if cfg.Screen.Encoder == "vaapi" {
		fmt.Fprintf(stdout, "Encoder:      vaapi (screen.encoder in %s); ov-desk uses OpenH264 where VA-API cannot run\n", g.paths.ConfigFile())
	} else {
		fmt.Fprintf(stdout, "Encoder:      openh264 (the default); to use the GPU, set \"screen\": {\"encoder\": \"vaapi\"} in %s and restart the Link\n", g.paths.ConfigFile())
	}
	return nil
}
