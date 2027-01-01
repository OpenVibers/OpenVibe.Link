package restream

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/pbkdf2"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// SRT places. ffmpeg's SRT takes the stream ID and the passphrase only as URL options, and those are on its command
// line. So ffmpeg is given a random stand-in for both and calls a relay on 127.0.0.1, which writes the real stream
// ID into the handshake and wraps the stream's key again with the real passphrase. The picture itself passes through
// untouched: it is encrypted by ffmpeg with a key the place can now open, and the relay never sees it in the clear.

// SRTLatencyMS is a place's latency when it names none, as OpenRestream's (workers/restream/ffmpeg-args.js).
const SRTLatencyMS = 120

const (
	srtHandshake = 0x0000
	srtExt       = 0x7fff // a user message: subtype 3 and 4 carry new keys for a running stream
	srtKMReq     = 3
	srtKMRsp     = 4
	srtSID       = 5
)

// checkSRT resolves an srt://host:port place once, as check does for RTMP.
func (s *Sender) checkSRT(ctx context.Context, p Place, u *url.URL) (target, error) {
	if u.Hostname() == "" || u.Port() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return target{}, errors.New("an SRT place needs srt://host:port, with its stream ID and passphrase set apart")
	}
	if p.Key == "" {
		return target{}, errors.New("this place has no stream ID")
	}
	if len(p.Key) > 512 {
		return target{}, errors.New("the stream ID is longer than 512 characters")
	}
	if n := len(p.Passphrase); n != 0 && (n < 10 || n > 79) {
		return target{}, errors.New("an SRT passphrase is 10 to 79 characters")
	}
	if p.LatencyMS < 0 || p.LatencyMS > 60000 {
		return target{}, errors.New("an SRT latency is 0 to 60000 ms")
	}
	if _, ok := presets[p.Need]; p.Need != "" && !ok {
		return target{}, errors.New("this place asks for a quality Link does not know")
	}
	ip, err := s.resolve(ctx, u.Hostname(), p.Lent)
	if err != nil {
		return target{}, err
	}
	return target{srt: true, host: u.Hostname(), addr: net.JoinHostPort(ip.String(), u.Port())}, nil
}

// srtArgs is what ffmpeg is told: the relay's address and the stand-ins, never the place's own.
func srtArgs(port int, p Place, sid, pass string) []string {
	ms := p.LatencyMS
	if ms == 0 {
		ms = SRTLatencyMS
	}
	q := url.Values{"mode": {"caller"}, "latency": {itoa(ms * 1000)}, "pkt_size": {"1316"}, "streamid": {sid}}
	if pass != "" {
		q.Set("passphrase", pass)
	}
	return []string{"-f", "mpegts", "-mpegts_flags", "+resend_headers", "srt://127.0.0.1:" + itoa(port) + "?" + q.Encode()}
}

// srtSwap is what one relay puts in and takes out again.
type srtSwap struct {
	sid          []byte
	phPass, pass string
	mu           sync.Mutex
	sent         map[string][]byte // the key message the place got → the one ffmpeg sent, for the place's answer
	refused      string
}

// srtRelay takes the datagrams of this place's ffmpeg on 127.0.0.1 (ours says which: those of any other process are
// dropped) and sends them to the checked address, changing only the stream ID and the key messages. It reports why it
// ended, or nil.
func (s *Sender) srtRelay(ctx context.Context, at slot, t target, sw *srtSwap, ours peerCheck) (int, <-chan error, error) {
	ln, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return 0, nil, err
	}
	up, err := s.opt.Dial(ctx, "udp", t.addr)
	if err != nil {
		ln.Close()
		return 0, nil, errors.New("could not reach the place")
	}
	sw.sent = map[string][]byte{}
	done := make(chan error, 1)
	var ff net.Addr
	var ffMu sync.Mutex
	stop := context.AfterFunc(ctx, func() { ln.Close(); up.Close() })
	back := make(chan error, 1)
	go func() { // the place → ffmpeg
		buf := make([]byte, 1<<16)
		for {
			// SRT answers all the time (acknowledgements, keep-alives each second): a place silent for LiveAck has
			// stopped taking the stream, and its relay ends so the place is tried again.
			if err := up.SetReadDeadline(time.Now().Add(s.opt.Backoff.LiveAck)); err != nil {
				back <- err
				ln.Close()
				return
			}
			n, err := up.Read(buf)
			if err != nil {
				back <- err
				ln.Close()
				return
			}
			pkt := sw.fromPlace(buf[:n])
			ffMu.Lock()
			to := ff
			ffMu.Unlock()
			if to != nil {
				_, _ = ln.WriteTo(pkt, to)
			}
		}
	}()
	go func() { // ffmpeg → the place, counted
		defer stop()
		defer up.Close()
		out := s.metered(up, at)
		buf := make([]byte, 1<<16)
		var werr error
		others := map[string]bool{} // senders that are not this attempt's ffmpeg
		for {
			n, from, err := ln.ReadFromUDP(buf)
			if err != nil {
				break
			}
			ffMu.Lock()
			known := ff
			ffMu.Unlock()
			if known == nil && !others[from.String()] {
				if ours(ctx, "udp", from, ln.LocalAddr()) {
					ffMu.Lock()
					ff, known = from, from
					ffMu.Unlock()
				} else if others[from.String()] = true; len(others) > 64 {
					clear(others)
				}
			}
			same := known != nil && known.String() == from.String()
			if !same { // only this attempt's own ffmpeg
				continue
			}
			if _, werr = out.Write(sw.toPlace(buf[:n])); werr != nil && !isRefused(werr) {
				break
			}
		}
		sw.mu.Lock()
		refused := sw.refused
		sw.mu.Unlock()
		var berr error
		select {
		case berr = <-back:
		case <-time.After(100 * time.Millisecond):
		}
		switch {
		case refused != "":
			done <- errors.New(refused)
		case werr != nil && !isRefused(werr):
			done <- werr
		case errors.Is(berr, os.ErrDeadlineExceeded) && ctx.Err() == nil:
			done <- errors.New("the place stopped taking the stream")
		case isRefused(berr) || isRefused(werr):
			done <- errors.New("could not reach the place")
		default:
			done <- nil
		}
	}()
	return ln.LocalAddr().(*net.UDPAddr).Port, done, nil
}

func isRefused(err error) bool {
	return err != nil && strings.Contains(err.Error(), "connection refused")
}

// toPlace changes a datagram from ffmpeg: the stream ID in the handshake, and every key message, wrapped again.
func (sw *srtSwap) toPlace(p []byte) []byte {
	typ, sub, ok := srtControl(p)
	switch {
	case !ok:
		return p
	case typ == srtHandshake && len(p) >= 64:
		return sw.exts(p, func(kind uint16, body []byte) []byte {
			switch kind {
			case srtSID:
				return srtWords(sw.sid)
			case srtKMReq:
				return sw.rewrap(body)
			}
			return body
		})
	case typ == srtExt && sub == srtKMReq:
		return append(bytes.Clone(p[:16]), sw.rewrap(p[16:])...)
	}
	return p
}

// fromPlace gives ffmpeg back the key message it sent, where the place answers with the one it got, and notes a
// refusal in the place's own words.
func (sw *srtSwap) fromPlace(p []byte) []byte {
	typ, sub, ok := srtControl(p)
	switch {
	case !ok:
		return p
	case typ == srtHandshake && len(p) >= 64:
		if hs := binary.BigEndian.Uint32(p[36:40]); hs >= 1000 && hs < 4000 {
			sw.mu.Lock()
			sw.refused = srtRefusal(hs)
			sw.mu.Unlock()
		}
		return sw.exts(p, func(kind uint16, body []byte) []byte {
			if kind == srtKMRsp {
				return sw.original(body)
			}
			return body
		})
	case typ == srtExt && sub == srtKMRsp:
		return append(bytes.Clone(p[:16]), sw.original(p[16:])...)
	}
	return p
}

func srtRefusal(hs uint32) string {
	switch hs {
	case 1010, 1011:
		return "the place refused the passphrase"
	case 2401, 2403, 2404:
		return "the place refused the stream ID"
	}
	return "the place refused the connection"
}

// srtControl is a control packet's type and subtype.
func srtControl(p []byte) (uint16, uint16, bool) {
	if len(p) < 16 || p[0]&0x80 == 0 {
		return 0, 0, false
	}
	return binary.BigEndian.Uint16(p[0:2]) & 0x7fff, binary.BigEndian.Uint16(p[2:4]), true
}

// exts rebuilds a handshake with each extension (after the 48-byte handshake body) passed through f.
func (sw *srtSwap) exts(p []byte, f func(uint16, []byte) []byte) []byte {
	out := bytes.Clone(p[:64])
	for rest := p[64:]; len(rest) >= 4; {
		kind, n := binary.BigEndian.Uint16(rest[0:2]), int(binary.BigEndian.Uint16(rest[2:4]))*4
		if len(rest) < 4+n {
			return p
		}
		body := f(kind, rest[4:4+n])
		out = binary.BigEndian.AppendUint16(out, kind)
		out = binary.BigEndian.AppendUint16(out, uint16(len(body)/4))
		out, rest = append(out, body...), rest[4+n:]
	}
	return out
}

// srtWords is a stream ID as SRT sends it: padded to whole 4-byte words, each word's bytes in reverse.
func srtWords(s []byte) []byte {
	b := make([]byte, (len(s)+3)/4*4)
	copy(b, s)
	for i := 0; i < len(b); i += 4 {
		b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
	}
	return b
}

// rewrap opens a key message with the stand-in passphrase and wraps the same keys with the real one. A message it
// cannot read goes on as it is, and the place refuses it.
func (sw *srtSwap) rewrap(km []byte) []byte {
	out, ok := rewrapKM(km, sw.phPass, sw.pass)
	if !ok {
		return km
	}
	sw.mu.Lock()
	sw.sent[string(out)] = bytes.Clone(km)
	sw.mu.Unlock()
	return out
}

func (sw *srtSwap) original(km []byte) []byte {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	if o, ok := sw.sent[string(km)]; ok {
		return o
	}
	return km
}

// rewrapKM: an SRT key message (haicrypt: version 1, type 2, sign 0x2029) holds a salt and the stream's keys
// wrapped (RFC 3394) with a key made from the passphrase: PBKDF2-HMAC-SHA1, 2048 rounds, the salt's last 8 bytes.
func rewrapKM(km []byte, from, to string) ([]byte, bool) {
	if len(km) < 16 || km[0] != 0x12 || km[1] != 0x20 || km[2] != 0x29 || from == "" || to == "" {
		return nil, false
	}
	slen, klen, keys := int(km[14])*4, int(km[15])*4, map[byte]int{1: 1, 2: 1, 3: 2}[km[3]&3]
	if slen < 8 || (klen != 16 && klen != 24 && klen != 32) || keys == 0 || len(km) != 16+slen+keys*klen+8 {
		return nil, false
	}
	salt := km[16+slen-8 : 16+slen]
	kekFrom, err1 := pbkdf2.Key(sha1.New, from, salt, 2048, klen)
	kekTo, err2 := pbkdf2.Key(sha1.New, to, salt, 2048, klen)
	if err1 != nil || err2 != nil {
		return nil, false
	}
	plain, ok := keyUnwrap(kekFrom, km[16+slen:])
	if !ok {
		return nil, false
	}
	defer clear(plain)
	return append(bytes.Clone(km[:16+slen]), keyWrap(kekTo, plain)...), true
}

var kwIV = []byte{0xa6, 0xa6, 0xa6, 0xa6, 0xa6, 0xa6, 0xa6, 0xa6}

func keyWrap(kek, plain []byte) []byte {
	c, _ := aes.NewCipher(kek)
	n := len(plain) / 8
	out := append(bytes.Clone(kwIV), plain...)
	b := make([]byte, 16)
	for j := range 6 {
		for i := 1; i <= n; i++ {
			copy(b, out[:8])
			copy(b[8:], out[8*i:8*i+8])
			c.Encrypt(b, b)
			binary.BigEndian.PutUint64(out[:8], binary.BigEndian.Uint64(b[:8])^uint64(n*j+i))
			copy(out[8*i:], b[8:])
		}
	}
	return out
}

func keyUnwrap(kek, wrapped []byte) ([]byte, bool) {
	c, err := aes.NewCipher(kek)
	if err != nil || len(wrapped)%8 != 0 || len(wrapped) < 24 {
		return nil, false
	}
	n := len(wrapped)/8 - 1
	a, r := bytes.Clone(wrapped[:8]), bytes.Clone(wrapped[8:])
	b := make([]byte, 16)
	for j := 5; j >= 0; j-- {
		for i := n; i >= 1; i-- {
			binary.BigEndian.PutUint64(b[:8], binary.BigEndian.Uint64(a)^uint64(n*j+i))
			copy(b[8:], r[8*(i-1):8*i])
			c.Decrypt(b, b)
			copy(a, b[:8])
			copy(r[8*(i-1):], b[8:])
		}
	}
	if !bytes.Equal(a, kwIV) {
		clear(r)
		return nil, false
	}
	return r, true
}
