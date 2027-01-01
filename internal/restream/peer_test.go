package restream

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// anyone is the check for tests that call a relay themselves: their own connection is the ffmpeg.
func anyone(context.Context, string, net.Addr, net.Addr) bool { return true }

// taps keeps what the relay sends to the place, one buffer a connection.
type taps struct {
	mu   sync.Mutex
	sent []*bytes.Buffer
}

func (tp *taps) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	tp.mu.Lock()
	defer tp.mu.Unlock()
	b := &bytes.Buffer{}
	tp.sent = append(tp.sent, b)
	return tapConn{c, tp, b}, nil
}

func (tp *taps) saw(s string) bool {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	for _, b := range tp.sent {
		if bytes.Contains(b.Bytes(), []byte(s)) {
			return true
		}
	}
	return false
}

type tapConn struct {
	net.Conn
	tp *taps
	b  *bytes.Buffer
}

func (c tapConn) Write(p []byte) (int, error) {
	c.tp.mu.Lock()
	c.b.Write(p)
	c.tp.mu.Unlock()
	return c.Conn.Write(p)
}

func clipFor(t *testing.T) (ff, clip string) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	clip = filepath.Join(t.TempDir(), "clip.ts")
	if out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=64x36:rate=10",
		"-t", "2", "-c:v", "libx264", "-preset", "ultrafast", "-g", "10", "-f", "mpegts", clip).CombinedOutput(); err != nil {
		t.Fatalf("make a clip: %v %s", err, out)
	}
	return ff, clip
}

// Any account on the machine reads ffmpeg's command line (ps): the relay's port and the stand-in key. One that gets
// to the relay before ffmpeg (which first reads a second of its input) used to be taken, and its publish went to the
// place with the person's real key swapped in. This test is that other process: it connects first.
func TestTheRTMPRelayTakesOnlyItsOwnFFmpeg(t *testing.T) {
	ff, clip := clipFor(t)
	key := "the-persons-real-key"
	server, log := platform(t, ff, key)
	tp := &taps{}
	var first atomic.Bool // the test got in first at least once
	hook := func(_ context.Context, a []string) {
		if !strings.Contains(strings.Join(a, " "), "-rtmp_playpath ") {
			return
		}
		first.Store(true) // every attempt: the place may not be listening yet for the first ones
		var ph, dest string
		for j := range a[:len(a)-1] {
			if a[j] == "-rtmp_playpath" {
				ph = a[j+1]
			}
		}
		dest = a[len(a)-1] // rtmp://127.0.0.1:<port>/live
		u, _ := url.Parse(dest)
		c, err := net.Dial("tcp", u.Host)
		if err != nil {
			t.Errorf("reach the relay: %v", err)
			return
		}
		t.Cleanup(func() { c.Close() })
		publish := rtmpChunks(3, 20, amfCommand("publish", ph, "INTRUDER-MARK"), 128)
		_, _ = c.Write(append(bytes.Repeat([]byte{3}, 3073), publish...))
	}
	s := New(Options{FFmpeg: ff, AllowPrivate: true, Dial: tp.dial, spawned: hook,
		Backoff: Backoff{Base: 20 * time.Millisecond, Max: 200 * time.Millisecond, LiveAck: 20 * time.Second}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- s.Run(ctx, Source{URL: clip, Input: []string{"-re", "-stream_loop", "-1"}}, []Place{{ID: "p", Server: server, Key: key}})
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "the place goes live, or the other process's publish reaches it", 30*time.Second, func() bool {
		st := s.States()
		return tp.saw("INTRUDER-MARK") || (len(st) == 1 && st[0].State == "live")
	})
	if tp.saw("INTRUDER-MARK") {
		t.Fatal("another process's publish reached the place, with the person's key swapped in")
	}
	waitFor(t, "the place gets the picture", 10*time.Second, func() bool { return strings.Contains(log.String(), "64x36") })
	if !first.Load() {
		t.Fatal("the test never got in first")
	}
}

// The same for SRT: the first sender on the relay's port was taken as ffmpeg, its handshake got the real stream ID,
// and the person's own ffmpeg was shut out.
func TestTheSRTRelayTakesOnlyItsOwnFFmpeg(t *testing.T) {
	ff, clip := clipFor(t)
	place, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer place.Close()
	var mu sync.Mutex
	var got [][]byte
	go func() {
		buf := make([]byte, 1<<16)
		for {
			n, _, err := place.ReadFromUDP(buf)
			if err != nil {
				return
			}
			mu.Lock()
			got = append(got, bytes.Clone(buf[:n]))
			mu.Unlock()
		}
	}()
	marker := []byte{0xde, 0xad, 0xbe, 0xef}
	seen := func() (ours, theirs int) {
		mu.Lock()
		defer mu.Unlock()
		for _, p := range got {
			if bytes.Contains(p, marker) {
				theirs++
			} else {
				ours++
			}
		}
		return
	}
	var first atomic.Bool
	hook := func(_ context.Context, a []string) {
		dest := a[len(a)-1]
		if !strings.HasPrefix(dest, "srt://127.0.0.1:") || first.Swap(true) {
			return
		}
		u, _ := url.Parse(dest)
		c, err := net.Dial("udp", u.Host)
		if err != nil {
			t.Errorf("reach the relay: %v", err)
			return
		}
		t.Cleanup(func() { c.Close() })
		// A conclusion handshake with a stream ID of its own, marked so the place can tell it.
		hs := make([]byte, 64)
		hs[0] = 0x80
		binary.BigEndian.PutUint32(hs[36:40], 0xffffffff)
		copy(hs[56:60], marker)
		sid := srtWords([]byte("nobody-sid--"))
		hs = append(hs, 0, srtSID, 0, byte(len(sid)/4))
		_, _ = c.Write(append(hs, sid...))
	}
	s := New(Options{FFmpeg: ff, AllowPrivate: true, spawned: hook,
		Backoff: Backoff{Base: 20 * time.Millisecond, Max: 200 * time.Millisecond, LiveAck: 20 * time.Second}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- s.Run(ctx, Source{URL: clip, Input: []string{"-re", "-stream_loop", "-1"}},
			[]Place{{ID: "srt", Server: "srt://" + place.LocalAddr().String(), Key: "live/the-real-stream-id"}})
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "the relay passes on a datagram", 30*time.Second, func() bool { o, th := seen(); return o+th > 0 })
	waitFor(t, "ffmpeg's own handshakes reach the place", 10*time.Second, func() bool { o, _ := seen(); return o > 0 })
	if _, theirs := seen(); theirs > 0 {
		t.Fatalf("another process's handshake reached the place (%d datagrams), with the person's stream ID", theirs)
	}
	if !first.Load() {
		t.Fatal("the test never got in first")
	}
}

// What the system says of a socket is read the same way on every machine: /proc/net's words in this machine's byte
// order, and lsof's names.
func TestTheSocketOwnerIsReadFromTheSystemsOwnWords(t *testing.T) {
	word := func(a netip.AddrPort) string {
		b := a.Addr().AsSlice()
		var h string
		for i := 0; i < len(b); i += 4 {
			h += fmt.Sprintf("%08X", binary.NativeEndian.Uint32(b[i:i+4]))
		}
		return fmt.Sprintf("%s:%04X", h, a.Port())
	}
	ff := netip.MustParseAddrPort("127.0.0.1:41000")
	relay := netip.MustParseAddrPort("127.0.0.1:52000")
	other := netip.MustParseAddrPort("127.0.0.1:41001")
	any4 := netip.MustParseAddrPort("0.0.0.0:41000")
	any6 := netip.MustParseAddrPort("[::]:41000")
	line := func(l, r netip.AddrPort, inode string) string {
		return fmt.Sprintf("   0: %s %s 01 00000000:00000000 00:00000000 00000000  1000        0 %s 1 0000000000000000 20 4 30 10 -1", word(l), word(r), inode)
	}
	header := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	tcp := header + strings.Join([]string{line(ff, relay, "111"), line(relay, ff, "222"), line(other, relay, "333")}, "\n")
	if got := procSockets(tcp, false, ff, relay); len(got) != 1 || got[0] != "111" {
		t.Fatalf("tcp: %v", got)
	}
	zero := netip.MustParseAddrPort("0.0.0.0:0")
	udp := header + strings.Join([]string{line(any4, zero, "444"), line(other, zero, "555"), line(any6, netip.MustParseAddrPort("[::]:0"), "666"), line(ff, zero, "0")}, "\n")
	if got := procSockets(udp, true, ff, relay); strings.Join(got, ",") != "444,666" {
		t.Fatalf("udp: %v", got)
	}
	lsof := "p4242\nf3\nn127.0.0.1:41000->127.0.0.1:52000\nf4\nn*:41000\n"
	for _, c := range []struct {
		udp      bool
		from, to netip.AddrPort
		want     bool
	}{{false, ff, relay, true}, {false, other, relay, false}, {true, ff, relay, true}, {true, other, relay, false}} {
		if got := lsofOwns(lsof, c.udp, c.from, c.to); got != c.want {
			t.Errorf("lsof %v %v: %v", c.udp, c.from, got)
		}
	}
	if lsofOwns("p1\nf3\nn[::1]:41000->[::1]:52000\n", false, ff, relay) {
		t.Error("another address is not ffmpeg's")
	}
}
