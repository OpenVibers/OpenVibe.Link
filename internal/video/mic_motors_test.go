package video

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// The microphone while the motors run (2026-12-03, the owner: "the mic is still shit when driving the motors"): the
// chain with the neural denoiser, the ZeroMQ requests ffmpeg's azmq takes, and the denoiser following the motors.

func TestMotorFilterKeepsTheChainAndAddsTheDenoiserOff(t *testing.T) {
	f := MotorFilterFor("127.0.0.1:41234", "/var/cache/openvibe-link/rnnoise-bd.rnnn")
	if !strings.HasPrefix(f, `azmq=bind_address=tcp\\://127.0.0.1\\:41234,`) {
		t.Fatalf("azmq first, on loopback, its colons escaped: %s", f)
	}
	for _, want := range []string{"highpass=f=150:poles=2,highpass=f=150:poles=2", "lowpass=f=9000", "afftdn=nf=-30:tn=1",
		`arnndn@motors=m=/var/cache/openvibe-link/rnnoise-bd.rnnn:mix=0`} {
		if !strings.Contains(f, want) {
			t.Fatalf("missing %q in %s", want, f)
		}
	}
	if strings.Index(f, "arnndn@motors") > strings.Index(f, "alimiter") || !strings.HasSuffix(f, "alimiter=limit=0.8:level=disabled") {
		t.Fatalf("the denoiser before the limiter, the limiter last: %s", f)
	}
	if got := escapeFilterArg(`a:b,c`); got != `a\\:b\,c` {
		t.Fatalf("escape: %s", got)
	}
}

func TestHasFilterReadsFfmpegsList(t *testing.T) {
	list := " TSC arnndn            A->A       Reduce noise from speech using Recurrent Neural Networks.\n ... azmq              A->A       Receive commands through ZMQ and broker them to filters.\n"
	if !hasFilter(list, "arnndn") || !hasFilter(list, "azmq") || hasFilter(list, "zmq") {
		t.Fatal("arnndn and azmq found, zmq (the video filter) not")
	}
}

func TestModelFileIsWrittenOnceAndWhole(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	p, err := modelFile()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil || len(b) != len(rnnoiseModel) || len(b) < 100000 {
		t.Fatalf("the model at %s: %d bytes (%v)", p, len(b), err)
	}
	again, _ := modelFile()
	if again != p {
		t.Fatalf("the same file again: %s, %s", p, again)
	}
}

// fakeAzmq is a ZeroMQ REP socket enough to answer requests the way ffmpeg's azmq does ("0 Success").
type fakeAzmq struct {
	l    net.Listener
	mu   sync.Mutex
	got  []string
	done chan struct{}
}

func newFakeAzmq(t *testing.T) *fakeAzmq {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeAzmq{l: l, done: make(chan struct{})}
	go f.serve()
	t.Cleanup(func() { _ = l.Close() })
	return f
}

func (f *fakeAzmq) serve() {
	for {
		c, err := f.l.Accept()
		if err != nil {
			return
		}
		go f.conn(c)
	}
}

func (f *fakeAzmq) conn(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	g := make([]byte, 64)
	if _, err := io.ReadFull(r, g); err != nil || g[0] != 0xFF || g[9] != 0x7F || g[10] != 3 || string(g[12:16]) != "NULL" {
		return
	}
	mine := make([]byte, 64)
	copy(mine, []byte{0xFF, 0, 0, 0, 0, 0, 0, 0, 0x01, 0x7F, 3, 0})
	copy(mine[12:], "NULL")
	_, _ = c.Write(mine)
	read := func() (byte, []byte) {
		fl, err := r.ReadByte()
		if err != nil {
			return 0xFF, nil
		}
		n, _ := r.ReadByte()
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			return 0xFF, nil
		}
		return fl, b
	}
	if fl, b := read(); fl != 0x04 || !strings.Contains(string(b), "READY") || !strings.Contains(string(b), "Socket-Type") || !strings.HasSuffix(string(b), "REQ") {
		return
	}
	ready := append([]byte{5}, "READY"...)
	ready = append(ready, 11)
	ready = append(ready, "Socket-Type"...)
	ready = binary.BigEndian.AppendUint32(ready, 3)
	ready = append(ready, "REP"...)
	_, _ = c.Write(append([]byte{0x04, byte(len(ready))}, ready...))
	for {
		if fl, b := read(); fl != 0x01 || len(b) != 0 {
			return // the REQ envelope's empty delimiter comes first
		}
		fl, body := read()
		if fl != 0x00 {
			return
		}
		f.mu.Lock()
		f.got = append(f.got, string(body))
		f.mu.Unlock()
		reply := "0 Success"
		_, _ = c.Write(append([]byte{0x01, 0x00, 0x00, byte(len(reply))}, reply...))
	}
}

func (f *fakeAzmq) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.got...)
}

func TestZmqRequestsReachAzmqAndItsAnswerComesBack(t *testing.T) {
	f := newFakeAzmq(t)
	z := newZmqReq(f.l.Addr().String())
	defer z.Close()
	for _, cmd := range []string{"arnndn@motors mix 1.00", "arnndn@motors mix 0.00"} {
		got, err := z.Send(cmd)
		if err != nil || got != "0 Success" {
			t.Fatalf("%s → %q, %v", cmd, got, err)
		}
	}
	if c := f.commands(); len(c) != 2 || c[0] != "arnndn@motors mix 1.00" {
		t.Fatalf("one connection, two requests: %v", c)
	}
	z.Close()
	if _, err := newZmqReq("127.0.0.1:1").Send("x"); err == nil {
		t.Fatal("nobody listening: an error, not a hang")
	}
}

func TestTheDenoiserComesInWithTheMotorsAndGoesAfterThem(t *testing.T) {
	old := MotorTail
	MotorTail = 60 * time.Millisecond
	defer func() { MotorTail = old }()
	f := newFakeAzmq(t)
	m := NewMicSource("", "", nil)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		m.followMotors(stop, newZmqReq(f.l.Addr().String()), func() (time.Duration, bool) { return 0, false })
	}()
	// The controller has returned before MotorTail goes back (the deferred restore above runs after this one).
	defer func() { close(stop); <-done }()
	time.Sleep(80 * time.Millisecond)
	if c := f.commands(); len(c) != 0 {
		t.Fatalf("still motors: nothing sent (the chain starts with it off): %v", c)
	}
	m.Motors(true, time.Now().Add(250*time.Millisecond))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.HasSuffix(strings.Join(f.commands(), "|"), "mix 0.00") {
		time.Sleep(20 * time.Millisecond)
	}
	c := f.commands()
	want := []string{"mix 0.34", "mix 0.68", "mix 1.00"}
	for i, w := range want {
		if i >= len(c) || !strings.HasSuffix(c[i], w) {
			t.Fatalf("in at a third a step: %v", c)
		}
	}
	last := c[len(c)-1]
	if !strings.HasSuffix(last, "mix 0.00") || len(c) < 3+10 {
		t.Fatalf("out a tenth a step, to off: %v", c)
	}
	for _, cmd := range c {
		if !strings.HasPrefix(cmd, "arnndn@motors mix ") {
			t.Fatalf("only the motor denoiser's mix: %q", cmd)
		}
	}
	// A stop (a zero drive) starts the tail now, not at the old deadline.
	n := len(c)
	m.Motors(true, time.Now().Add(10*time.Second))
	time.Sleep(120 * time.Millisecond)
	m.Motors(false, time.Time{})
	until := time.Now().Add(2 * time.Second)
	for time.Now().Before(until) && !strings.HasSuffix(strings.Join(f.commands()[n:], "|"), "mix 0.00") {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.HasSuffix(strings.Join(f.commands()[n:], "|"), "mix 0.00") {
		t.Fatalf("stopped: the denoiser goes well before the 10 s deadline: %v", f.commands()[n:])
	}
}

// The real thing, where this machine's ffmpeg has arnndn and azmq: ffmpeg takes the mix while it runs.
func TestRealFfmpegTakesTheMixWhileItRuns(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil || !ffmpegHasMotorFilters("ffmpeg") {
		t.Skip("no ffmpeg with arnndn and azmq here")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	model, err := modelFile()
	if err != nil {
		t.Fatal(err)
	}
	addr, err := freeLoopbackPort()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-nostdin", "-re", "-f", "lavfi", "-i", "anoisesrc=d=4:r=48000:a=0.2",
		"-af", MotorFilterFor(addr, model), "-f", "null", "-")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	z := newZmqReq(addr)
	defer z.Close()
	var got string
	for i := 0; i < 100; i++ {
		got, err = z.Send("arnndn@motors mix 1.00")
		if err == nil {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if err != nil || !strings.HasPrefix(got, "0 ") {
		t.Fatalf("ffmpeg's answer %q, %v (stderr %s)", got, err, stderr.String())
	}
	if got, err := z.Send("arnndn@motors mix 0.00"); err != nil || !strings.HasPrefix(got, "0 ") {
		t.Fatalf("again: %q, %v", got, err)
	}
}
