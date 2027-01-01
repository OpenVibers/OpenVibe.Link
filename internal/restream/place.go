// Package restream sends one stream from this machine to as many places as it can carry (docs/restream.md).
package restream

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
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
}

// target is a checked place: the one address that is dialled, and what ffmpeg is told (never the key).
type target struct {
	tls, srt   bool
	host, addr string // the name (TLS, tcUrl) and the resolved address the relay connects to
	app, tcURL string
}

var errRefused = errors.New("this place is inside a network: allow that in Link's panel on this machine")

// errUnresolved is the one check that can pass later (a name server that did not answer): the place tries again.
var errUnresolved = errors.New("the place's name does not resolve")

// check resolves a place once and refuses addresses inside a network unless this machine's panel allowed them.
func (s *Sender) check(ctx context.Context, p Place) (target, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(p.Server), "/"))
	scheme := ""
	if err == nil {
		scheme = strings.ToLower(u.Scheme)
	}
	if scheme == "srt" {
		return s.checkSRT(ctx, p, u)
	}
	if p.Platform == "twitch" && scheme == "rtmp" {
		scheme = "rtmps"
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
	ip, err := s.resolve(ctx, host)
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

// resolve looks a host up once; every address it has must be public unless this machine's panel allowed the others.
// The place is then dialled at the first, never looked up again.
func (s *Sender) resolve(ctx context.Context, host string) (netip.Addr, error) {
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

// relay takes exactly one connection from this place's ffmpeg on 127.0.0.1, dials the checked address (TLS with the
// real name for rtmps) and swaps the key in on the way out. It reports why it ended, or nil.
func (s *Sender) relay(ctx context.Context, i int, t target, ph, key []byte) (int, <-chan error, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, nil, err
	}
	done := make(chan error, 1)
	go func() {
		stop := context.AfterFunc(ctx, func() { ln.Close() })
		defer stop()
		c, err := ln.Accept()
		ln.Close()
		if err != nil {
			done <- nil
			return
		}
		defer c.Close()
		raw, err := s.opt.Dial(ctx, "tcp", t.addr)
		if err != nil {
			done <- errors.New("could not reach the place")
			return
		}
		up := raw
		if t.tls {
			up = tls.Client(raw, &tls.Config{ServerName: t.host, MinVersion: tls.VersionTLS12})
		}
		defer up.Close()
		// The end of the attempt (no answer in time, or Stop) ends the relay too, even while it waits on a place that
		// says nothing, or on a TLS handshake it never finishes. A close of ours is not the place closing.
		var cut, closed atomic.Bool
		unwatch := context.AfterFunc(ctx, func() { cut.Store(true); raw.Close(); c.Close() })
		defer unwatch()
		go func() { _, _ = io.Copy(c, up); closed.Store(!cut.Load()); c.Close() }()
		var bad *tls.CertificateVerificationError
		// Counted (and reserved in the one budget) before it is sent, and each write must be taken within LiveAck.
		out := &metered{w: stallGuard{up, s.opt.Backoff.LiveAck}, s: s, i: i}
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

// swapCopy copies ffmpeg's bytes to the place, writing key over every placeholder in the RTMP commands after the
// handshake (C0, C1, C2: 3073 bytes). It holds back only a tail that could be the start of a placeholder, so a
// command is never kept waiting for more bytes.
func swapCopy(dst io.Writer, src io.Reader, ph, key []byte) error {
	skip, window := 1+1536+1536, 64<<10
	buf := make([]byte, 32<<10)
	var held []byte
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
			held = bytes.ReplaceAll(append(held, data...), ph, key)
			keep := 0
			for k := min(len(ph)-1, len(held)); k > 0 && window > 0; k-- {
				if bytes.HasSuffix(held, ph[:k]) {
					keep = k
					break
				}
			}
			if _, werr := dst.Write(held[:len(held)-keep]); werr != nil {
				return werr
			}
			held = append([]byte(nil), held[len(held)-keep:]...)
		}
		if err != nil {
			_, _ = dst.Write(held)
			return err
		}
	}
	_, err := io.Copy(dst, src)
	return err
}

func itoa(n int) string { return strconv.Itoa(n) }
