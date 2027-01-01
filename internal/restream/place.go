// Package restream sends one stream from this machine to as many places as it can carry (docs/restream.md).
package restream

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/egress"
)

// Place is one platform this machine sends to. Key and Passphrase are never logged, never put in an error and never
// given to ffmpeg.
type Place struct {
	ID         string // a name for the person, unique in a run
	Platform   string // twitch, kick, youtube or custom
	Server     string // rtmp:// or rtmps://host[:port]/app, or srt://host:port
	Key        string // the stream key; for SRT, the stream ID
	Passphrase string // SRT only; "" sends without encryption
	LatencyMS  int    // SRT only; 0 is SRTLatencyMS
	Need       string // "" passes the picture on as it is; else a preset of encode.go, one encode shared by all with it
	// Lent is a place of somebody this machine is lent to (lend.go): rtmps:// and public addresses only, whatever the
	// panel allows for the machine's own person, so the key is never readable on the lender's line or sent into their
	// home. SRT is refused too: its stream ID crosses the line in the clear.
	Lent bool
}

// target is a checked place: the one address that is dialled, and what ffmpeg is told (never the key).
type target struct {
	tls, srt   bool
	host, addr string // the name (TLS, tcUrl) and the resolved address the relay connects to
	app, tcURL string
}

var errRefused = errors.New("this place is inside a network: allow that in Link's panel on this machine")

// A lent machine's two refusals (Place.Lent).
var (
	errLentTLS    = errors.New("a lent machine sends only over rtmps://, so the key cannot be read on its line")
	errLentPublic = errors.New("a lent machine sends only to public addresses")
)

// refusal: a place that stays refused for the run (not a failure that is tried again).
func refusal(err error) bool { return err == errRefused || err == errLentTLS || err == errLentPublic }

// errUnresolved is a name that did not resolve this time: the place tries again later, as after any other failure.
var errUnresolved = errors.New("the place's name does not resolve")

// check resolves a place (once for the run, again only while that failed) and refuses addresses inside a network
// unless this machine's panel allowed them.
func (s *Sender) check(ctx context.Context, p Place) (target, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(p.Server), "/"))
	scheme := ""
	if err == nil {
		scheme = strings.ToLower(u.Scheme)
	}
	if p.Platform == "twitch" && scheme == "rtmp" {
		scheme = "rtmps"
	}
	if p.Lent && err == nil && scheme != "rtmps" {
		return target{}, errLentTLS
	}
	if scheme == "srt" {
		return s.checkSRT(ctx, p, u)
	}
	if err != nil || (scheme != "rtmp" && scheme != "rtmps") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return target{}, errors.New("a place needs an rtmp://, rtmps:// or srt:// address")
	}
	if p.Key == "" {
		return target{}, errors.New("this place has no key")
	}
	if _, ok := presets[p.Need]; p.Need != "" && !ok {
		return target{}, errors.New("this place asks for a quality Link does not know")
	}
	app := strings.Trim(u.Path, "/")
	if p.Platform == "kick" && !strings.HasSuffix("/"+app, "/app") {
		app = strings.TrimPrefix(app+"/app", "/")
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"rtmp": "1935", "rtmps": "443"}[scheme]
	}
	host := u.Hostname()
	ip, err := s.resolve(ctx, host, p.Lent)
	if err != nil {
		return target{}, err
	}
	return target{tls: scheme == "rtmps", host: host, addr: net.JoinHostPort(ip.String(), port), app: app,
		tcURL: scheme + "://" + net.JoinHostPort(host, port) + "/" + app}, nil
}

// private: may this machine send to addresses inside a network? Only its own panel says so.
func (s *Sender) private() bool {
	return s.opt.AllowPrivate || (s.opt.AllowPrivateNow != nil && s.opt.AllowPrivateNow())
}

// resolve looks a host up once; every address it has must be public unless this machine's panel allowed the others
// (never for a lent place). The place is then dialled at the first, never looked up again.
func (s *Sender) resolve(ctx context.Context, host string, lent bool) (netip.Addr, error) {
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		found, err := s.opt.Resolve(ctx, host)
		if err != nil || len(found) == 0 {
			return netip.Addr{}, errUnresolved
		}
		for _, f := range found {
			if a, ok := netip.AddrFromSlice(f.IP); ok {
				ips = append(ips, a.Unmap())
			}
		}
	}
	for _, ip := range ips {
		if lent && !egress.Public(ip) {
			return netip.Addr{}, errLentPublic
		}
		if !egress.Public(ip) && !s.private() {
			return netip.Addr{}, errRefused
		}
	}
	if len(ips) == 0 {
		return netip.Addr{}, errUnresolved
	}
	return ips[0], nil
}

// placeholder is a random stand-in of the key's length: ffmpeg publishes with it, the relay writes the key instead.
func placeholder(n int) []byte {
	const abc = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = abc[int(b[i])%len(abc)]
	}
	return b
}

// relay takes exactly one connection from this place's ffmpeg on 127.0.0.1 (ours says which: one from any other
// process is closed unread), dials the checked address (TLS with the real name for rtmps) and swaps the key in on the
// way out. It reports why it ended, or nil.
func (s *Sender) relay(ctx context.Context, at slot, t target, ph, key []byte, ours peerCheck) (int, <-chan error, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, nil, err
	}
	done := make(chan error, 1)
	go func() {
		stop := context.AfterFunc(ctx, func() { ln.Close() })
		defer stop()
		var c net.Conn
		for c == nil {
			conn, err := ln.Accept()
			if err != nil {
				done <- nil
				return
			}
			if ours(ctx, "tcp", conn.RemoteAddr(), conn.LocalAddr()) {
				c = conn
			} else {
				conn.Close()
			}
		}
		ln.Close()
		defer c.Close()
		raw, err := s.opt.Dial(ctx, "tcp", t.addr)
		if err != nil {
			done <- errors.New("could not reach the place")
			return
		}
		up := raw
		if t.tls {
			up = tls.Client(raw, &tls.Config{ServerName: t.host, MinVersion: tls.VersionTLS12, RootCAs: s.opt.roots})
		}
		defer up.Close()
		// The end of the attempt (no answer in time, or Stop) ends the relay too, even while it waits on a place that
		// says nothing, or on a TLS handshake it never finishes. A close of ours is not the place closing.
		var cut, closed atomic.Bool
		unwatch := context.AfterFunc(ctx, func() { cut.Store(true); raw.Close(); c.Close() })
		defer unwatch()
		// The place's answers go to ffmpeg with the key put back to the stand-in (a platform may say "<key> is now
		// published"), so ffmpeg never has the key, not even in what it reads.
		go func() { _ = swapCopy(c, up, key, ph); closed.Store(!cut.Load()); c.Close() }()
		var bad *tls.CertificateVerificationError
		// Counted (and reserved in the one budget) before it is sent, and each write must be taken within LiveAck.
		out := s.metered(stallGuard{up, s.opt.Backoff.LiveAck}, at)
		if err := swapCopy(out, c, ph, key); errors.As(err, &bad) {
			done <- errors.New("the place's certificate is not valid for its name")
		} else if errors.Is(err, egress.ErrDayUsed) || errors.Is(err, egress.ErrMonthUsed) {
			done <- err
		} else if errors.Is(err, os.ErrDeadlineExceeded) {
			done <- errors.New("the place stopped taking the stream")
		} else if closed.Load() {
			done <- errors.New("the place closed the connection")
		} else {
			done <- nil
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, done, nil
}

// stallGuard is the way to the place: a write that the place does not take within d (it stopped reading) fails, so
// the relay ends, ffmpeg's connection closes and the place starts again instead of hanging "live" with nothing sent.
type stallGuard struct {
	net.Conn
	d time.Duration
}

func (g stallGuard) Write(b []byte) (int, error) {
	if err := g.Conn.SetWriteDeadline(time.Now().Add(g.d)); err != nil {
		return 0, err
	}
	return g.Conn.Write(b)
}

// swapCopy copies one side of an RTMP connection, writing to over every from (the same length) inside the command
// messages after the handshake (C0, C1, C2 or S0, S1, S2: 3073 bytes). It reads the chunk stream, so a stand-in that
// ffmpeg splits over two chunks (a key longer than about 100 bytes, at RTMP's first chunk size of 128) is still found,
// and every chunk keeps its size and place. It holds back only a command (or a chunk size) whose last chunk has not
// come yet, never a picture. After the first 64 KB it is a plain copy.
func swapCopy(dst io.Writer, src io.Reader, from, to []byte) error {
	skip, window := 1+1536+1536, 64<<10
	buf := make([]byte, 32<<10)
	sw := chunkSwap{from: from, to: to, size: 128, streams: map[uint32]*chunkStream{}}
	for window > 0 {
		n, err := src.Read(buf)
		data := buf[:n]
		if k := min(skip, len(data)); k > 0 {
			if _, werr := dst.Write(data[:k]); werr != nil {
				return werr
			}
			skip, data = skip-k, data[k:]
		}
		if len(data) > 0 {
			window -= len(data)
			if out := sw.feed(data, window <= 0); len(out) > 0 {
				if _, werr := dst.Write(out); werr != nil {
					return werr
				}
			}
		}
		if err != nil {
			_, _ = dst.Write(sw.rest())
			return err
		}
	}
	_, err := io.Copy(dst, src)
	return err
}

// chunkStream is one RTMP chunk stream's last header, and where the message being read sits in the held bytes.
type chunkStream struct {
	length, got int
	typ         byte
	ext         bool     // its last header carried an extended timestamp, so a continuing chunk does too
	spans       [][2]int // where a held message's bytes are, from the start of the held bytes
}

// held is whether this message is kept until it is whole: a command (AMF0 or AMF3) that may carry the stand-in, or a
// chunk size that changes how the next chunks are read.
func (c *chunkStream) held() bool { return c.typ == 20 || c.typ == 17 || c.typ == 1 }

type chunkSwap struct {
	from, to []byte
	size     int
	streams  map[uint32]*chunkStream
	pending  []byte // bytes read and not yet written
	pos      int    // pending[:pos] is read as chunks
	left     int    // bytes left in the payload of the chunk at pos
	cur      *chunkStream
}

// feed takes the next bytes and gives back what can be written now (everything, when all is true).
func (w *chunkSwap) feed(data []byte, all bool) []byte {
	w.pending = append(w.pending, data...)
	for {
		if w.left > 0 {
			n := min(w.left, len(w.pending)-w.pos)
			if n == 0 {
				break
			}
			if w.cur.held() {
				w.cur.spans = append(w.cur.spans, [2]int{w.pos, w.pos + n})
			}
			w.cur.got, w.left, w.pos = w.cur.got+n, w.left-n, w.pos+n
			if w.left == 0 && w.cur.got == w.cur.length {
				w.whole(w.cur)
			}
			continue
		}
		if !w.header() {
			break
		}
	}
	if all {
		return w.rest()
	}
	keep := w.pos // a header not yet whole waits for the rest of it
	for _, c := range w.streams {
		if c.got < c.length && len(c.spans) > 0 {
			keep = min(keep, c.spans[0][0])
		}
	}
	return w.take(keep)
}

// header reads one chunk header at pos, or reports that it has not all come yet.
func (w *chunkSwap) header() bool {
	b := w.pending[w.pos:]
	if len(b) < 1 {
		return false
	}
	format, id, n := b[0]>>6, uint32(b[0]&0x3f), 1
	switch id {
	case 0:
		if len(b) < 2 {
			return false
		}
		id, n = 64+uint32(b[1]), 2
	case 1:
		if len(b) < 3 {
			return false
		}
		id, n = 64+uint32(b[1])+uint32(b[2])<<8, 3
	}
	c := w.streams[id]
	if c == nil {
		c = &chunkStream{}
	}
	m := [4]int{11, 7, 3, 0}[format]
	if len(b) < n+m {
		return false
	}
	h := b[n : n+m]
	ext := c.ext
	if m >= 3 {
		ext = h[0] == 0xff && h[1] == 0xff && h[2] == 0xff
	}
	if ext {
		m += 4
	}
	if len(b) < n+m {
		return false
	}
	w.streams[id], c.ext = c, ext
	if format <= 1 {
		c.length, c.typ, c.got = int(h[3])<<16|int(h[4])<<8|int(h[5]), h[6], 0
		c.spans = nil
	} else if c.got >= c.length {
		c.got, c.spans = 0, nil // the next message, with the last one's length and type
	}
	w.pos += n + m
	w.cur, w.left = c, min(w.size, c.length-c.got)
	if c.got == c.length {
		w.whole(c)
	}
	return true
}

// whole handles a message that has all come: the stand-in is swapped in a command, and a chunk size is taken.
func (w *chunkSwap) whole(c *chunkStream) {
	if !c.held() {
		return
	}
	var msg []byte
	for _, s := range c.spans {
		msg = append(msg, w.pending[s[0]:s[1]]...)
	}
	if c.typ == 1 {
		if len(msg) >= 4 {
			w.size = max(1, int(binary.BigEndian.Uint32(msg)&0x7fffffff))
		}
	} else if len(w.from) > 0 && len(w.from) == len(w.to) {
		msg = bytes.ReplaceAll(msg, w.from, w.to)
		for _, s := range c.spans {
			msg = msg[copy(w.pending[s[0]:s[1]], msg):]
		}
	}
	c.spans = nil
}

// take gives back the first n held bytes and moves every place kept in them along.
func (w *chunkSwap) take(n int) []byte {
	out := append([]byte(nil), w.pending[:n]...)
	w.pending, w.pos = append(w.pending[:0], w.pending[n:]...), w.pos-n
	for _, c := range w.streams {
		for i := range c.spans {
			c.spans[i][0], c.spans[i][1] = c.spans[i][0]-n, c.spans[i][1]-n
		}
	}
	return out
}

// rest gives back everything still held, as it is.
func (w *chunkSwap) rest() []byte {
	out := w.take(len(w.pending))
	for _, c := range w.streams {
		c.spans = nil
	}
	w.pos, w.left = 0, 0
	return out
}

func itoa(n int) string { return strconv.Itoa(n) }
