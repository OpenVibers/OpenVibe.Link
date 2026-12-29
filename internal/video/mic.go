package video

// The robot's microphone on its stream (2026-12-02, the owner: "i just plugged in a usb mic for it so put that on the
// stream"). ffmpeg reads an ALSA capture device and encodes 20 ms Opus frames into an Ogg stream; the frames are read
// out of it as they come and handed to the WHIP publisher's audio track one per 20 ms (Publisher.SetMicSink), so the
// viewers hear the room the robot is in. A device that goes away (unplugged) is retried with a backoff.

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MicSource captures one microphone. With Setting ("auto" or a device) it finds the device again before every start,
// so a microphone plugged in after the Link started, or unplugged and plugged back (its card may get a new name), is
// picked up on its own (the owner, 12-02: "make it save. i just plugged in the microphone").
type MicSource struct {
	Device  string // an ALSA device, as plughw:CARD=Device (used when Setting is empty)
	Setting string // video.audio: "auto" or a device, looked up before each start
	FFmpeg  string // ffmpeg to run (default: ffmpeg on PATH)
	Log     *slog.Logger

	frames chan []byte
	state  atomic.Value // "starting", "live", "retrying: <why>"

	// PlainFilter keeps MicFilter alone (no motor denoiser, mic_motors.go), whatever the ffmpeg has.
	PlainFilter bool
	motors      *motorState
	motorsOnce  sync.Once
}

// findMicrophone is FindMicrophone (tests replace it).
var findMicrophone = FindMicrophone

// NewMicSourceFor is the microphone a video.audio setting names, looked up before every start.
func NewMicSourceFor(setting, ffmpeg string, log *slog.Logger) *MicSource {
	m := NewMicSource("", ffmpeg, log)
	m.Setting = setting
	return m
}

// NewMicSource is a microphone on an ALSA device.
func NewMicSource(device, ffmpeg string, log *slog.Logger) *MicSource {
	if log == nil {
		log = slog.Default()
	}
	m := &MicSource{Device: device, FFmpeg: ffmpeg, Log: log.With("component", "mic"), frames: make(chan []byte, 64)}
	m.state.Store("starting")
	return m
}

// State is starting, live, or retrying with the reason.
func (m *MicSource) State() string { return m.state.Load().(string) }

// Frames is the microphone's 20 ms Opus frames as ffmpeg makes them (Publisher.SetMicFrames sends each as it comes).
func (m *MicSource) Frames() <-chan []byte { return m.frames }

// Next is the next 20 ms Opus frame, or nil when none is waiting. A backlog (the capture clock a little faster than
// the publisher's) is dropped down to a few frames, so the sound never falls behind the picture.
func (m *MicSource) Next() []byte {
	for len(m.frames) > 6 {
		<-m.frames
	}
	select {
	case f := <-m.frames:
		return f
	default:
		return nil
	}
}

// Argv is the ffmpeg command for the device.
func (m *MicSource) Argv() []string { return m.argvFor(m.Device, MicFilter) }

func (m *MicSource) tool() string {
	if m.FFmpeg == "" {
		return "ffmpeg"
	}
	return m.FFmpeg
}

func (m *MicSource) argvFor(device, filter string) []string {
	return []string{m.tool(), "-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "alsa", "-ac", "1", "-ar", "48000", "-i", device,
		// MicFilter: rumble out, noise down, peaks held (see its comment); with the motor denoiser when it can.
		"-af", filter,
		"-c:a", "libopus", "-b:a", "64k", "-vbr", "on", "-application", "audio", "-frame_duration", "20",
		// In-band FEC: a packet lost on the robot's Wi-Fi is rebuilt from the next one (the viewers' decoders use it).
		"-fec", "1", "-packet_loss", "10",
		"-f", "ogg", "-page_duration", "20000", "-flush_packets", "1", "pipe:1"}
}

// MicFilter is the microphone's ffmpeg filter chain. A robot's mic sits on the chassis: on the Adeept (2026-12-02)
// 98 % of what a USB mic heard was below 300 Hz, tones from 20 to 270 Hz pulsing three times a second (the board's
// and charger's buzz through the body), which buried speech ("the mic is still trash"). Two 2-pole high-passes at
// 150 Hz (24 dB an octave), a low-pass at 9 kHz (above it a cheap mic gives hiss), adaptive FFT noise reduction that
// follows a steady hum (tn), and a limiter below full scale so the encoder never clips.
const MicFilter = "highpass=f=150:poles=2,highpass=f=150:poles=2,lowpass=f=9000,afftdn=nf=-30:tn=1,alimiter=limit=0.8:level=disabled"

// MicStall is how long a running microphone may produce nothing before its ffmpeg is restarted. A Raspberry Pi has no
// clock battery: an ffmpeg started at boot, before the clock is set, went silent when the clock jumped 11 minutes
// (2026-12-02), and only a restart brought the sound back.
var MicStall = 3 * time.Second

// MicPoll is how often a microphone that is not plugged in is looked for again.
var MicPoll = 10 * time.Second

// Run captures until ctx ends, restarting ffmpeg with a backoff when it stops, and waiting for a microphone while
// none is plugged in.
func (m *MicSource) Run(ctx context.Context) {
	backoff := 2 * time.Second
	waiting := false
	for ctx.Err() == nil {
		device := m.Device
		if m.Setting != "" {
			device = findMicrophone(m.Setting)
		}
		if device == "" {
			if !waiting {
				m.Log.Info("waiting for a microphone", "audio", m.Setting)
				waiting = true
			}
			m.state.Store("waiting for a microphone")
			select {
			case <-ctx.Done():
				return
			case <-time.After(MicPoll):
			}
			continue
		}
		waiting = false
		started := time.Now()
		err := m.runOnce(ctx, device)
		if ctx.Err() != nil {
			return
		}
		why := "ffmpeg ended"
		if err != nil {
			why = err.Error()
		}
		m.state.Store("retrying: " + why)
		m.Log.Warn("microphone stopped; retrying", "device", device, "err", why, "in", backoff)
		if time.Since(started) > time.Minute {
			backoff = 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// motorFilter is the filter chain with the motor denoiser and the address its commands go to, or MicFilter and "" when
// this ffmpeg cannot (no arnndn or azmq), the model cannot be written, or PlainFilter says not to.
func (m *MicSource) motorFilter() (string, string) {
	if m.PlainFilter || !ffmpegHasMotorFilters(m.tool()) {
		return MicFilter, ""
	}
	model, err := modelFile()
	if err != nil {
		m.Log.Warn("microphone without the motor denoiser", "err", err)
		return MicFilter, ""
	}
	addr, err := freeLoopbackPort()
	if err != nil {
		return MicFilter, ""
	}
	return MotorFilterFor(addr, model), addr
}

func (m *MicSource) runOnce(ctx context.Context, device string) error {
	filter, zaddr := m.motorFilter()
	argv := m.argvFor(device, filter)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stderr strings.Builder
	cmd.Stderr = &limitedWriter{w: &stderr, n: 2000}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	m.state.Store("live")
	m.Log.Info("microphone on", "device", device, "motor_denoiser", zaddr != "")
	var finalCPU atomic.Int64 // total + 1 once Wait has reaped this child
	if zaddr != "" {
		stopMotors := make(chan struct{})
		defer close(stopMotors)
		liveCPU, done := processCPU(cmd.Process.Pid)
		clock := func() (time.Duration, bool) {
			if final := finalCPU.Load(); final > 0 {
				return time.Duration(final - 1), true
			}
			return liveCPU()
		}
		go func() {
			defer done()
			m.followMotors(stopMotors, newZmqReq(zaddr), clock)
		}()
	}
	// The stall watchdog: no frame for MicStall (after a first grace of twice that) kills ffmpeg; Run starts it again.
	var lastFrame atomic.Int64
	lastFrame.Store(time.Now().Add(MicStall).UnixNano())
	watch, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	go func() {
		tick := time.NewTicker(MicStall / 3)
		defer tick.Stop()
		for {
			select {
			case <-watch.Done():
				return
			case <-tick.C:
				if time.Since(time.Unix(0, lastFrame.Load())) > MicStall {
					m.Log.Warn("microphone stalled; restarting it", "device", device, "silent_for", MicStall)
					if cmd.Process != nil {
						_ = cmd.Process.Kill()
					}
					return
				}
			}
		}
	}()
	readErr := ReadOggOpus(bufio.NewReaderSize(out, 64*1024), func(frame []byte) {
		lastFrame.Store(time.Now().UnixNano())
		select {
		case m.frames <- frame:
		default: // full: the oldest goes (Next keeps the backlog short anyway)
			select {
			case <-m.frames:
			default:
			}
			m.frames <- frame
		}
	})
	waitErr := cmd.Wait()
	if state := cmd.ProcessState; state != nil {
		finalCPU.Store(int64(state.UserTime()+state.SystemTime()) + 1)
	}
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return errors.New(msg)
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return readErr
	}
	return waitErr
}

// ReadOggOpus reads an Ogg Opus stream page by page and emits each audio packet (the header pages, granule 0, are
// skipped). It returns at the end of the stream.
func ReadOggOpus(r io.Reader, emit func([]byte)) error {
	header := make([]byte, 27)
	var current []byte
	for {
		if _, err := io.ReadFull(r, header); err != nil {
			return err
		}
		if string(header[0:4]) != "OggS" {
			return errors.New("mic: the stream is not Ogg")
		}
		granule := binary.LittleEndian.Uint64(header[6:14])
		table := make([]byte, int(header[26]))
		if _, err := io.ReadFull(r, table); err != nil {
			return err
		}
		for _, lacing := range table {
			seg := make([]byte, int(lacing))
			if _, err := io.ReadFull(r, seg); err != nil {
				return err
			}
			current = append(current, seg...)
			if lacing < 255 {
				if granule > 0 && len(current) > 0 {
					emit(current)
				}
				current = nil
			}
		}
	}
}

var cardLine = regexp.MustCompile(`^\s*(\d+)\s+\[(\S+)\s*\]:\s*(\S+)`)
var pcmLine = regexp.MustCompile(`^(\d+)-(\d+):.*\bcapture\b`)

// FindMicrophone picks the ALSA capture device for a setting: "" or "off" is none, "auto" the first USB sound card
// that can capture (plughw:CARD=<id>,DEV=<n>), anything else is used as it is.
func FindMicrophone(setting string) string {
	cards, _ := os.ReadFile("/proc/asound/cards")
	pcm, _ := os.ReadFile("/proc/asound/pcm")
	return PickMicrophone(setting, string(cards), string(pcm))
}

// PickMicrophone is FindMicrophone over the given /proc/asound/cards and /proc/asound/pcm texts.
func PickMicrophone(setting, cards, pcm string) string {
	s := strings.TrimSpace(setting)
	if s == "" || s == "off" || s == "none" {
		return ""
	}
	if s != "auto" {
		return s
	}
	usb := map[string]string{} // card index → its id, for the USB cards
	for _, line := range strings.Split(cards, "\n") {
		if m := cardLine.FindStringSubmatch(line); m != nil && strings.EqualFold(m[3], "USB-Audio") {
			usb[strings.TrimLeft(m[1], "0")+"#"] = m[2]
		}
	}
	for _, line := range strings.Split(pcm, "\n") {
		m := pcmLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		if id, ok := usb[strings.TrimLeft(m[1], "0")+"#"]; ok {
			dev := strings.TrimLeft(m[2], "0")
			if dev == "" {
				dev = "0"
			}
			return fmt.Sprintf("plughw:CARD=%s,DEV=%s", id, dev)
		}
	}
	return ""
}
