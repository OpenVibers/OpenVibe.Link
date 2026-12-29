package video

import (
	"bytes"
	"context"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

// The robot's microphone (2026-12-02): which device "auto" picks, and the Opus frames read out of ffmpeg's Ogg.

const testCards = ` 0 [vc4hdmi0       ]: vc4-hdmi - vc4-hdmi-0
                      vc4-hdmi-0
 2 [Headphones     ]: bcm2835_headpho - bcm2835 Headphones
                      bcm2835 Headphones
 3 [Device         ]: USB-Audio - USB2.0 Device
                      Generic USB2.0 Device at usb-0000:01:00.0-1.4, full speed
 4 [Mic            ]: USB-Audio - USB PnP Sound Device
                      C-Media Electronics Inc. USB PnP Sound Device at usb-0000:01:00.0-1.3, full speed
`

const testPCM = `00-00: MAI PCM i2s-hifi-0 : MAI PCM i2s-hifi-0 : playback 1
02-00: bcm2835 Headphones : bcm2835 Headphones : playback 8
03-00: USB Audio : USB Audio : playback 1
04-00: USB Audio : USB Audio : capture 1
`

func TestPickMicrophone(t *testing.T) {
	if got := PickMicrophone("auto", testCards, testPCM); got != "plughw:CARD=Mic,DEV=0" {
		t.Fatalf("auto picked %q, want the USB card that captures (the speaker only plays)", got)
	}
	if got := PickMicrophone("auto", testCards, "03-00: USB Audio : USB Audio : playback 1\n"); got != "" {
		t.Fatalf("no capture device: got %q", got)
	}
	if got := PickMicrophone("hw:5,0", testCards, testPCM); got != "hw:5,0" {
		t.Fatalf("a named device is used as it is: %q", got)
	}
	for _, off := range []string{"", "off", "none"} {
		if got := PickMicrophone(off, testCards, testPCM); got != "" {
			t.Fatalf("%q: got %q", off, got)
		}
	}
}

func TestReadOggOpusFromFFmpeg(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg here")
	}
	m := &MicSource{Device: "sine"}
	argv := m.Argv()
	// The same encoder settings as the microphone, over a one-second tone.
	enc := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1:sample_rate=48000"}
	for i := 0; i < len(argv); i++ {
		if argv[i] == "-c:a" {
			enc = append(enc, argv[i:]...)
			break
		}
	}
	out, err := exec.Command(ff, enc...).Output()
	if err != nil {
		t.Skipf("ffmpeg cannot encode Opus here: %v", err)
	}
	var frames [][]byte
	_ = ReadOggOpus(bytes.NewReader(out), func(f []byte) { frames = append(frames, f) })
	if len(frames) < 45 || len(frames) > 55 {
		t.Fatalf("one second is about 50 frames of 20 ms, got %d", len(frames))
	}
	for _, f := range frames {
		if len(f) == 0 || bytes.HasPrefix(f, []byte("OpusHead")) || bytes.HasPrefix(f, []byte("OpusTags")) {
			t.Fatal("only audio frames, never the Ogg headers")
		}
	}
}

func TestMicWaitsForAMicrophonePluggedInLater(t *testing.T) {
	old, oldPoll := findMicrophone, MicPoll
	defer func() { findMicrophone, MicPoll = old, oldPoll }()
	MicPoll = 10 * time.Millisecond
	// The third look ends the run, so the count never depends on how late a busy machine wakes a 10 ms timer (a Windows
	// runner once fitted only two looks into a fixed 80 ms, 2026-12-27). The deadline only catches a loop that stopped.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var asked atomic.Int32
	findMicrophone = func(setting string) string {
		if setting != "auto" {
			t.Errorf("looked up %q", setting)
		}
		if asked.Add(1) == 3 {
			cancel()
		}
		return "" // nothing plugged in yet
	}
	m := NewMicSourceFor("auto", "", nil)
	m.Run(ctx)
	if asked.Load() < 3 {
		t.Fatalf("looked for a microphone %d times; it keeps looking while none is plugged in", asked.Load())
	}
	if m.State() != "waiting for a microphone" {
		t.Fatalf("state %q", m.State())
	}
}

func TestMicNextKeepsTheBacklogShort(t *testing.T) {
	m := NewMicSource("x", "", nil)
	for i := 0; i < 20; i++ {
		m.frames <- []byte{byte(i)}
	}
	first := m.Next()
	if first == nil || first[0] < 13 {
		t.Fatalf("a long backlog is dropped to the newest few, got frame %v", first)
	}
	for m.Next() != nil {
	}
	if m.Next() != nil {
		t.Fatal("nothing waiting is nil")
	}
}
