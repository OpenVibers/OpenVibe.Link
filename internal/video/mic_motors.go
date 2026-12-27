package video

// The microphone while the robot's own motors run (2026-12-03, the owner: "the mic is still shit when driving the motors
// use some intelligent way to noise cancel it"). Measured on the Adeept's stream (vod 6840, lined up with Bot's command
// audit): driving raised the sound 10 dB from 100 Hz to 12 kHz, most of it at 1 to 4 kHz, over speech, in bursts that
// start and stop with every press; the FFT denoiser (afftdn) follows a steady hum and took 0.1 dB off it. A speech-
// trained neural denoiser (RNNoise, ffmpeg's arnndn, the "beguiling-drafter" model: voice over recording noise) took the
// driving noise down 25 dB and the robot's own speech 8 dB, so speech stood 19 dB over the motors instead of 2.
//
// The Link knows when the motors run: it hands every drive command to the driver. So the denoiser comes in only then,
// in the same moment (about 60 ms to full), stays while the motors spin down (MotorTail), and fades back out over
// 200 ms; the rest of the time the room sounds as it is (the tank, the music, the laughter RNNoise would take out).
// ffmpeg takes the change while it runs, through its azmq filter on a loopback port: a ZeroMQ REQ socket spoken here
// (ZMTP 3.0, NULL security), so the Link needs no ZeroMQ library. An ffmpeg without arnndn or azmq keeps MicFilter.

import (
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// rnnoiseModel is "beguiling-drafter" (GregorR/rnnoise-models, 2018-08-30: voice over recording noise; the models are
// not subject to copyright, their README says).
//
//go:embed rnnoise/bd.rnnn
var rnnoiseModel []byte

// MotorTail is how long the denoiser stays after the motors were last told to run (they spin down, and the sound still
// in ffmpeg's buffers was heard while they ran).
var MotorTail = 350 * time.Millisecond

// motorStepUp and motorStepDown are the denoiser's change a 20 ms step: in at a third a step, out at a tenth.
const (
	motorStepUp   = 0.34
	motorStepDown = 0.1
	motorTick     = 20 * time.Millisecond
)

// motorFilterName is the arnndn instance the commands name.
const motorFilterName = "arnndn@motors"

// MotorFilterFor is MicFilter with the motor denoiser: azmq listening on addr (host:port on loopback) for its
// commands, and arnndn with the model at modelPath, off (mix 0) until the motors run.
func MotorFilterFor(addr, modelPath string) string {
	return "azmq=bind_address=" + escapeFilterArg("tcp://"+addr) + "," + MicFilter[:strings.LastIndex(MicFilter, ",alimiter")] +
		"," + motorFilterName + "=m=" + escapeFilterArg(modelPath) + ":mix=0" + MicFilter[strings.LastIndex(MicFilter, ",alimiter"):]
}

// escapeFilterArg escapes a filter option value for -af (see the two levels below).
func escapeFilterArg(s string) string {
	esc := func(s, special string) string {
		var b strings.Builder
		for _, r := range s {
			if strings.ContainsRune(special, r) {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
		return b.String()
	}
	// -af is read twice: the option level first (':' '\' quote), then the graph level ('\' quote '[' ']' ',' ';'),
	// so 127.0.0.1:5599 is written 127.0.0.1\\:5599 (the form that worked on the Pi).
	return esc(esc(s, `:\'`), `\'[],;`)
}

var (
	filtersMu    sync.Mutex
	filtersKnown = map[string]bool{}
)

// ffmpegHasMotorFilters says whether this ffmpeg has arnndn and azmq (asked once per ffmpeg).
var ffmpegHasMotorFilters = func(tool string) bool {
	filtersMu.Lock()
	defer filtersMu.Unlock()
	if v, ok := filtersKnown[tool]; ok {
		return v
	}
	// At most 5 s: an ffmpeg that never answers keeps the plain chain, never the microphone.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, tool, "-hide_banner", "-filters").Output()
	ok := err == nil && hasFilter(string(out), "arnndn") && hasFilter(string(out), "azmq")
	filtersKnown[tool] = ok
	return ok
}

func hasFilter(list, name string) bool {
	for _, line := range strings.Split(list, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == name {
			return true
		}
	}
	return false
}

// modelFile writes the embedded model once (to the user's cache, else the temp directory) and answers its path.
func modelFile() (string, error) {
	sum := sha256.Sum256(rnnoiseModel)
	name := "rnnoise-bd-" + hex.EncodeToString(sum[:4]) + ".rnnn"
	var dirs []string
	if d, err := os.UserCacheDir(); err == nil {
		dirs = append(dirs, filepath.Join(d, "openvibe-link"))
	}
	dirs = append(dirs, filepath.Join(os.TempDir(), "openvibe-link"))
	var last error
	for _, dir := range dirs {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && st.Size() == int64(len(rnnoiseModel)) {
			return p, nil
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			last = err
			continue
		}
		tmp, err := os.CreateTemp(dir, name+".*")
		if err != nil {
			last = err
			continue
		}
		_, werr := tmp.Write(rnnoiseModel)
		cerr := tmp.Close()
		if werr != nil || cerr != nil {
			_ = os.Remove(tmp.Name())
			last = errors.Join(werr, cerr)
			continue
		}
		if err := os.Rename(tmp.Name(), p); err != nil {
			_ = os.Remove(tmp.Name())
			last = err
			continue
		}
		return p, nil
	}
	return "", fmt.Errorf("mic: the noise model could not be written: %w", last)
}

// freeLoopbackPort is a port on 127.0.0.1 nobody listens on right now (azmq binds it a moment later).
func freeLoopbackPort() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr, nil
}

// ── The motors' state, and the denoiser following it ──────────────────────────────────────────────────────────────

// motorState is when the motors were last told to run until, shared by the agent (Motors) and the mic's controller.
type motorState struct {
	mu    sync.Mutex
	until time.Time
	poke  chan struct{}
}

func newMotorState() *motorState { return &motorState{poke: make(chan struct{}, 1)} }

// set records a drive command: running until `until` (zero or past: stopped now).
func (s *motorState) set(running bool, until time.Time) {
	s.mu.Lock()
	if running {
		if until.After(s.until) {
			s.until = until
		}
	} else {
		s.until = time.Now()
	}
	s.mu.Unlock()
	select {
	case s.poke <- struct{}{}:
	default:
	}
}

// running says whether the motors run now (the tail included).
func (s *motorState) running(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return now.Before(s.until.Add(MotorTail))
}

// Motors tells the microphone the robot's motors run until `until` (a drive command and its deadline), or stopped
// (running false: a zero drive, a halt). The denoiser follows at once.
func (m *MicSource) Motors(running bool, until time.Time) {
	m.motorsOnce.Do(func() { m.motors = newMotorState() })
	m.motors.set(running, until)
}

// followMotors sends the denoiser's mix to ffmpeg as the motors start and stop, until stop closes. A command that
// fails (ffmpeg not listening yet, or restarting) is tried again on the next step.
func (m *MicSource) followMotors(stop <-chan struct{}, z *zmqReq, clock func() (time.Duration, bool)) {
	m.motorsOnce.Do(func() { m.motors = newMotorState() })
	defer z.Close()
	now := time.Now()
	cost := newDenoiseCost(now, m.motors.commanded(now), clock)
	observed := mixOff
	observe := func(final bool) {
		now := time.Now()
		report := final || now.Sub(cost.reported) >= time.Minute
		cost.sample(now, m.motors.commanded(now), observed, report)
		if report {
			cost.report(m.Log, now)
		}
	}
	defer observe(true)
	tick := time.NewTicker(motorTick)
	defer tick.Stop()
	mix, sent := 0.0, 0.0 // the chain starts with it off (mix=0)
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
		case <-m.motors.poke:
		}
		observe(false)
		target := 0.0
		if m.motors.running(time.Now()) {
			target = 1
		}
		switch {
		case mix < target:
			mix = min(target, mix+motorStepUp)
		case mix > target:
			mix = max(target, mix-motorStepDown)
		}
		if mix == sent {
			continue
		}
		wire := strconv.FormatFloat(mix, 'f', 2, 64)
		observed = mixUnknown
		observe(false)
		reply, err := z.Send(fmt.Sprintf("%s mix %s", motorFilterName, wire))
		observed = observedMix(wire, reply, err)
		observe(false)
		if err != nil {
			continue
		}
		sent = mix
	}
}

// ── A ZeroMQ REQ socket, enough for ffmpeg's azmq (ZMTP 3.0, NULL mechanism) ───────────────────────────────────────

type zmqReq struct {
	addr    string
	timeout time.Duration
	conn    net.Conn
	r       *bufio.Reader
}

func newZmqReq(addr string) *zmqReq { return &zmqReq{addr: addr, timeout: time.Second} }

// Send sends one request and answers the reply's body. Any error drops the connection; the next Send makes a new one.
func (z *zmqReq) Send(body string) (string, error) {
	if z.conn == nil {
		if err := z.dial(); err != nil {
			return "", err
		}
	}
	_ = z.conn.SetDeadline(time.Now().Add(z.timeout))
	// A REQ message: the empty delimiter (more follows), then the body.
	msg := append([]byte{0x01, 0x00}, frameHeader(0x00, len(body))...)
	msg = append(msg, body...)
	if _, err := z.conn.Write(msg); err != nil {
		z.Close()
		return "", err
	}
	var reply []byte
	for {
		flags, data, err := z.readFrame()
		if err != nil {
			z.Close()
			return "", err
		}
		if flags&0x04 != 0 {
			continue // a command (a heartbeat): not part of the reply
		}
		if len(data) > 0 {
			reply = data
		}
		if flags&0x01 == 0 {
			break
		}
	}
	return string(reply), nil
}

func (z *zmqReq) dial() error {
	c, err := net.DialTimeout("tcp", z.addr, z.timeout)
	if err != nil {
		return err
	}
	_ = c.SetDeadline(time.Now().Add(z.timeout))
	z.conn, z.r = c, bufio.NewReader(c)
	greeting := make([]byte, 64)
	copy(greeting, []byte{0xFF, 0, 0, 0, 0, 0, 0, 0, 0x01, 0x7F, 3, 0})
	copy(greeting[12:], "NULL")
	if _, err := c.Write(greeting); err != nil {
		z.Close()
		return err
	}
	peer := make([]byte, 64)
	if _, err := io.ReadFull(z.r, peer); err != nil {
		z.Close()
		return err
	}
	if peer[0] != 0xFF || peer[9] != 0x7F || peer[10] < 3 {
		z.Close()
		return errors.New("zmq: the peer does not speak ZMTP 3")
	}
	// READY, Socket-Type REQ.
	var ready []byte
	ready = append(ready, 5)
	ready = append(ready, "READY"...)
	ready = append(ready, 11)
	ready = append(ready, "Socket-Type"...)
	ready = binary.BigEndian.AppendUint32(ready, 3)
	ready = append(ready, "REQ"...)
	if _, err := c.Write(append(frameHeader(0x04, len(ready)), ready...)); err != nil {
		z.Close()
		return err
	}
	flags, data, err := z.readFrame()
	if err != nil {
		z.Close()
		return err
	}
	if flags&0x04 == 0 || len(data) < 6 || string(data[1:6]) != "READY" {
		z.Close()
		return errors.New("zmq: the peer did not answer READY")
	}
	return nil
}

// frameHeader is a frame's flags and size (short up to 255 bytes, long beyond).
func frameHeader(flags byte, n int) []byte {
	if n <= 255 {
		return []byte{flags, byte(n)}
	}
	return binary.BigEndian.AppendUint64([]byte{flags | 0x02}, uint64(n))
}

func (z *zmqReq) readFrame() (byte, []byte, error) {
	flags, err := z.r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	var n uint64
	if flags&0x02 != 0 {
		var b [8]byte
		if _, err := io.ReadFull(z.r, b[:]); err != nil {
			return 0, nil, err
		}
		n = binary.BigEndian.Uint64(b[:])
	} else {
		b, err := z.r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		n = uint64(b)
	}
	if n > 1<<20 {
		return 0, nil, errors.New("zmq: a frame over 1 MB")
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(z.r, data); err != nil {
		return 0, nil, err
	}
	return flags, data, nil
}

// Close drops the connection.
func (z *zmqReq) Close() {
	if z.conn != nil {
		_ = z.conn.Close()
	}
	z.conn, z.r = nil, nil
}
