package restream

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSRTPlacesAreCheckedAndRefusedInsideANetworkUnlessAllowed(t *testing.T) {
	resolve := func(_ context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(map[string]string{"home.example": "192.168.1.20"}[host])}}, nil
	}
	s := New(Options{Resolve: resolve})
	for _, server := range []string{"srt://127.0.0.1:9000", "srt://10.0.0.5:9000", "srt://home.example:9000"} {
		if _, err := s.check(context.Background(), Place{Server: server, Key: "id"}); err != errRefused {
			t.Errorf("%s: %v, want refused", server, err)
		}
	}
	if tg, err := s.check(context.Background(), Place{Server: "srt://203.0.114.7:9000", Key: "id"}); err != nil || !tg.srt || tg.addr != "203.0.114.7:9000" {
		t.Fatalf("a public SRT place: %+v %v", tg, err)
	}
	allowed := New(Options{Resolve: resolve, AllowPrivate: true})
	if tg, err := allowed.check(context.Background(), Place{Server: "srt://home.example:9000", Key: "id"}); err != nil || tg.addr != "192.168.1.20:9000" {
		t.Fatalf("allowed in the panel: %+v %v", tg, err)
	}
	for _, p := range []Place{{Server: "srt://203.0.114.7", Key: "id"}, {Server: "srt://203.0.114.7:9000?streamid=x", Key: "id"},
		{Server: "srt://203.0.114.7:9000"}, {Server: "srt://203.0.114.7:9000", Key: "id", Passphrase: "short"}} {
		if _, err := s.check(context.Background(), p); err == nil || err == errRefused {
			t.Errorf("%+v: %v, want a plain refusal", p, err)
		}
	}
}

func TestKeyWrapMatchesRFC3394(t *testing.T) {
	kek, _ := hex.DecodeString("000102030405060708090A0B0C0D0E0F")
	key, _ := hex.DecodeString("00112233445566778899AABBCCDDEEFF")
	want, _ := hex.DecodeString("1FA68B0A8112B447AEF34BD8FB5A7B829D3E862371D2CFE5")
	if got := keyWrap(kek, key); !bytes.Equal(got, want) {
		t.Fatalf("wrap: %x", got)
	}
	if got, ok := keyUnwrap(kek, want); !ok || !bytes.Equal(got, key) {
		t.Fatalf("unwrap: %x %v", got, ok)
	}
	if _, ok := keyUnwrap(key, want); ok {
		t.Fatal("a wrong key unwraps")
	}
	// What a real ffmpeg sent as its stream ID "PLACEHOLDERSTREAMIDxyz": each word's bytes in reverse.
	if got := hex.EncodeToString(srtWords([]byte("PLACEHOLDERSTREAMIDxyz"))); got != "43414c504c4f48455352454441455254"+"7844494d00007a79" {
		t.Fatalf("stream ID words: %s", got)
	}
}

// srtSniffer stands between the relay and a real ffmpeg listening for SRT, and keeps every stream ID it sees.
func srtSniffer(t *testing.T, to string) (string, func() []string) {
	in, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close() })
	var mu sync.Mutex
	var sids []string
	var peer net.Addr
	up, err := net.Dial("udp", to)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { up.Close() })
	go func() {
		buf := make([]byte, 1<<16)
		for {
			n, err := up.Read(buf)
			if err != nil {
				return
			}
			mu.Lock()
			p := peer
			mu.Unlock()
			_, _ = in.WriteTo(buf[:n], p)
		}
	}()
	go func() {
		buf := make([]byte, 1<<16)
		for {
			n, from, err := in.ReadFrom(buf)
			if err != nil {
				return
			}
			p := buf[:n]
			mu.Lock()
			peer = from
			if typ, _, ok := srtControl(p); ok && typ == srtHandshake && len(p) > 64 {
				for rest := p[64:]; len(rest) >= 4; {
					kind, l := binary.BigEndian.Uint16(rest[0:2]), int(binary.BigEndian.Uint16(rest[2:4]))*4
					if len(rest) < 4+l {
						break
					}
					if kind == srtSID {
						sids = append(sids, strings.TrimRight(string(srtWords(rest[4:4+l])), "\x00"))
					}
					rest = rest[4+l:]
				}
			}
			mu.Unlock()
			_, _ = up.Write(p)
		}
	}()
	return in.LocalAddr().String(), func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), sids...) }
}

func freeUDP(t *testing.T) string {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().String()
}

func TestAnSRTPlaceGetsItsStreamIDAndPassphraseThroughTheRelayOnly(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.ts")
	if out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=64x36:rate=10",
		"-t", "2", "-c:v", "libx264", "-preset", "ultrafast", "-g", "10", "-f", "mpegts", clip).CombinedOutput(); err != nil {
		t.Fatalf("make a clip: %v %s", err, out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Two fake platforms, each a real ffmpeg listening for SRT with its own passphrase; the second is given a wrong one.
	listen := func(pass, out string) string {
		addr := freeUDP(t)
		cmd := exec.CommandContext(ctx, ff, "-hide_banner", "-loglevel", "error", "-i",
			"srt://"+addr+"?mode=listener&passphrase="+pass, "-c", "copy", "-flush_packets", "1", "-f", "mpegts", out)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cancel(); _ = cmd.Wait() })
		return addr
	}
	got := filepath.Join(dir, "got.ts")
	good, sids := srtSniffer(t, listen("the-real-passphrase-1", got))
	bad := listen("another-passphrase-22", filepath.Join(dir, "bad.ts"))
	time.Sleep(300 * time.Millisecond) // the listeners bind
	places := []Place{
		{ID: "srt", Server: "srt://" + good, Key: "live/the-real-stream-id", Passphrase: "the-real-passphrase-1"},
		{ID: "wrong", Server: "srt://" + bad, Key: "live/another-id", Passphrase: "the-real-passphrase-1"},
	}
	var mu sync.Mutex
	var spawned []string
	s := New(Options{FFmpeg: ff, AllowPrivate: true,
		Backoff: Backoff{Base: 50 * time.Millisecond, Max: 500 * time.Millisecond, RapidCrash: 5 * time.Second, Stable: time.Minute, LiveAck: 10 * time.Second, MaxRestarts: 30, RapidGiveUp: 30},
		spawned: func(_ context.Context, a []string) {
			mu.Lock()
			spawned = append(spawned, strings.Join(a, " "))
			mu.Unlock()
		}})
	go func() { _ = s.Run(ctx, Source{URL: clip, Input: []string{"-re", "-stream_loop", "-1"}}, places) }()
	deadline := time.Now().Add(30 * time.Second)
	for {
		st := s.States()
		if len(st) == 2 && st[0].State == "live" && st[1].LastError == "the place refused the passphrase" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("states: %+v", st)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for time.Now().Before(deadline) {
		if fi, err := os.Stat(got); err == nil && fi.Size() > 4000 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if fi, err := os.Stat(got); err != nil || fi.Size() <= 4000 {
		t.Fatalf("the place got no picture it could open: %v", err)
	}
	if ids := sids(); len(ids) == 0 || ids[0] != "live/the-real-stream-id" {
		t.Fatalf("the place saw stream IDs %q", ids)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range spawned {
		for _, secret := range []string{"the-real-passphrase", "the-real-stream-id", "another-id"} {
			if strings.Contains(a, secret) {
				t.Fatalf("a secret reached ffmpeg's command line: %s", a)
			}
		}
	}
}

// A running stream's new keys (both, KK=3) come in a user message, as a real ffmpeg with kmrefreshrate sends them.
func TestNewKeysForARunningSRTStreamAreWrappedAgainBothWays(t *testing.T) {
	salt := bytes.Repeat([]byte{7}, 16)
	keys := bytes.Repeat([]byte{0x42, 0x99}, 16) // the even and the odd key, 16 bytes each
	kek := func(pass string) []byte {
		k, err := pbkdf2.Key(sha1.New, pass, salt[8:], 2048, 16)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	km := append([]byte{0x12, 0x20, 0x29, 0x03, 0, 0, 0, 0, 2, 0, 2, 0, 0, 0, 4, 4}, salt...)
	km = append(km, keyWrap(kek("stand-in-passphrase"), keys)...)
	msg := append([]byte{0xff, 0xff, 0x00, srtKMReq, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 9}, km...)
	sw := &srtSwap{phPass: "stand-in-passphrase", pass: "the-real-passphrase", sent: map[string][]byte{}}
	out := sw.toPlace(msg)
	if len(out) != len(msg) || !bytes.Equal(out[:48], msg[:48]) {
		t.Fatalf("the message changed beyond its wrapped keys: %x", out)
	}
	if got, ok := keyUnwrap(kek("the-real-passphrase"), out[48:]); !ok || !bytes.Equal(got, keys) {
		t.Fatal("the place cannot open the new keys with its passphrase")
	}
	answer := append([]byte{0xff, 0xff, 0x00, srtKMRsp}, out[4:]...)
	if back := sw.fromPlace(answer); !bytes.Equal(back[16:], km) {
		t.Fatal("ffmpeg does not get back the keys it sent, so it would take them for refused")
	}
}

// OpenRestream seals an SRT place's passphrase like its key, to this run, output and epoch (server/own-seal.js).
func TestWayAOpensAnSRTPlacesPassphraseInMemory(t *testing.T) {
	run, _ := ecdh.X25519().GenerateKey(rand.Reader)
	mk := base64.RawURLEncoding.EncodeToString(run.PublicKey().Bytes())
	w := &ownWorker{id: "wkr_1", run: run}
	var o heartOut
	o.ID, o.Epoch = "out_s", 4
	o.Destination.Platform, o.Destination.ServerURL, o.Destination.LatencyMS = "custom", "srt://ingest.example:9000", 300
	o.Sealed.StreamKey = sealTo(t, mk, "live/stream-id", "wkr_1/out_s/4/stream_key")
	o.Sealed.SRTPassphrase = sealTo(t, mk, "a passphrase with spaces", "wkr_1/out_s/4/srt_passphrase")
	p, err := w.place(o, "SRT place")
	if err != nil || p.Key != "live/stream-id" || p.Passphrase != "a passphrase with spaces" || p.LatencyMS != 300 {
		t.Fatalf("%+v %v", p, err)
	}
	o.Sealed.SRTPassphrase = sealTo(t, mk, "a passphrase with spaces", "wkr_1/out_s/3/srt_passphrase")
	if _, err := w.place(o, "SRT place"); err != errNotSealedHere {
		t.Fatalf("a passphrase sealed for another epoch: %v", err)
	}
}

// An SRT place that sends nothing back (it stopped taking the stream: SRT answers every datagram burst with
// acknowledgements and sends a keep-alive each second) ends its relay within LiveAck, so the place is tried again; and
// the end of the attempt ends the relay, as for RTMP. Before, the relay read from a silent place for ever.
func TestAnSRTRelayEndsWhenThePlaceGoesSilentAndWithItsAttempt(t *testing.T) {
	place, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer place.Close()
	go func() { // takes every datagram and never answers
		buf := make([]byte, 1<<16)
		for {
			if _, _, err := place.ReadFrom(buf); err != nil {
				return
			}
		}
	}()
	for _, silent := range []bool{true, false} {
		liveAck := 100 * time.Millisecond
		if !silent {
			liveAck = time.Minute // only the end of the attempt can end it
		}
		s := New(Options{Backoff: Backoff{LiveAck: liveAck},
			Dial: func(context.Context, string, string) (net.Conn, error) {
				return net.Dial("udp", place.LocalAddr().String())
			}})
		ctx, cancel := context.WithCancel(context.Background())
		port, done, err := s.srtRelay(ctx, s.add("srt"), target{srt: true, addr: place.LocalAddr().String()}, &srtSwap{sid: []byte("id")}, anyone)
		if err != nil {
			t.Fatal(err)
		}
		ff, err := net.Dial("udp", "127.0.0.1:"+itoa(port))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ff.Write(make([]byte, 188*7)); err != nil { // one datagram of the stream
			t.Fatal(err)
		}
		if !silent {
			time.Sleep(50 * time.Millisecond)
			cancel() // the attempt's LiveAck ran out, or Stop
		}
		select {
		case err := <-done:
			want := map[bool]string{true: "the place stopped taking the stream", false: "<nil>"}[silent]
			if got := fmt.Sprint(err); got != want {
				t.Fatalf("silent=%v: the relay ended with %s, want %s", silent, got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("silent=%v: the SRT relay kept waiting on a place that sends nothing back", silent)
		}
		cancel()
		ff.Close()
	}
}
