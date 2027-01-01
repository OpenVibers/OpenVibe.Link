package restream

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// A relay's port and ffmpeg's stand-ins are on ffmpeg's command line, and any account on this machine can read that
// (ps). Whoever reaches the relay first with the stand-ins would get the real key swapped in, and could send to the
// person's place. So a relay takes a connection (RTMP) or datagrams (SRT) only from a socket that the ffmpeg this
// Link started holds: ownsPeer asks the system whose socket it is.

// peerCheck says whether a connection from → to on 127.0.0.1 comes from this attempt's own ffmpeg.
type peerCheck func(ctx context.Context, network string, from, to net.Addr) bool

// child is the ffmpeg of one attempt: its process id once it has started.
type child struct {
	ready chan struct{}
	pid   int
}

func newChild() *child { return &child{ready: make(chan struct{})} }

// started is called once, right after the process started.
func (c *child) started(pid int) { c.pid = pid; close(c.ready) }

// owns waits for the process to start (a connection can come before it did: that one is never its own), then asks
// the system whether the socket at from is one of its own.
func (c *child) owns(ctx context.Context, network string, from, to net.Addr) bool {
	select {
	case <-c.ready:
	case <-ctx.Done():
		return false
	}
	f, ok1 := addrPort(from)
	t, ok2 := addrPort(to)
	return ok1 && ok2 && ownsPeer(c.pid, network, f, t)
}

func addrPort(a net.Addr) (netip.AddrPort, bool) {
	var ap netip.AddrPort
	switch v := a.(type) {
	case *net.TCPAddr:
		ap = v.AddrPort()
	case *net.UDPAddr:
		ap = v.AddrPort()
	default:
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()), true
}

// sameLocal: is local (a socket's own address) the one a datagram or connection from `from` came from? A socket bound
// to every address sends from 127.0.0.1 too.
func sameLocal(local, from netip.AddrPort) bool {
	a := local.Addr().Unmap()
	return local.Port() == from.Port() && (a == from.Addr() || a.IsUnspecified())
}

// procSockets reads /proc/net/{tcp,udp}[6]: the inodes of the sockets that may be the one at from, talking to to.
// For TCP that is the one connection from → to; for UDP every socket bound at from's port that sends from there
// (unconnected, or connected to to). A line it cannot read is skipped: no inode, nothing owned.
func procSockets(table string, udp bool, from, to netip.AddrPort) []string {
	var inodes []string
	for i, line := range strings.Split(table, "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 10 {
			continue
		}
		local, ok1 := procAddr(f[1])
		rem, ok2 := procAddr(f[2])
		if !ok1 || !ok2 || f[9] == "0" {
			continue
		}
		switch {
		case !udp && local == from && rem == to:
		case udp && sameLocal(local, from) && (rem.Port() == 0 || rem == to):
		default:
			continue
		}
		inodes = append(inodes, f[9])
	}
	return inodes
}

// procAddr reads one address of /proc/net: hex words in this machine's byte order, then a hex port.
func procAddr(s string) (netip.AddrPort, bool) {
	h, p, ok := strings.Cut(s, ":")
	port, err := strconv.ParseUint(p, 16, 16)
	raw, herr := hex.DecodeString(h)
	if !ok || err != nil || herr != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.AddrPort{}, false
	}
	b := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i += 4 {
		b = binary.NativeEndian.AppendUint32(b, binary.BigEndian.Uint32(raw[i:i+4]))
	}
	a, _ := netip.AddrFromSlice(b)
	return netip.AddrPortFrom(a.Unmap(), uint16(port)), true
}

// lsofOwns reads `lsof -nP -a -p <pid> -i <TCP|UDP> -F n`: does the process hold the socket at from (TCP: the
// connection from → to)?
func lsofOwns(out string, udp bool, from, to netip.AddrPort) bool {
	for _, line := range strings.Split(out, "\n") {
		name, ok := strings.CutPrefix(strings.TrimSpace(line), "n")
		if !ok {
			continue
		}
		l, r, connected := strings.Cut(name, "->")
		local, ok := lsofAddr(l)
		if !ok {
			continue
		}
		if !udp {
			if rem, ok := lsofAddr(r); ok && connected && local == from && rem == to {
				return true
			}
			continue
		}
		if sameLocal(local, from) {
			if rem, ok := lsofAddr(r); !connected || (ok && rem == to) {
				return true
			}
		}
	}
	return false
}

func lsofAddr(s string) (netip.AddrPort, bool) {
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return netip.AddrPort{}, false
	}
	h := strings.TrimSuffix(strings.TrimPrefix(s[:i], "["), "]")
	port, err := strconv.ParseUint(s[i+1:], 10, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	if h == "*" {
		h = "0.0.0.0"
	}
	a, err := netip.ParseAddr(h)
	if err != nil {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(a.Unmap(), uint16(port)), true
}
