//go:build linux

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/deskdisplay"
)

// TestWithAppArgsGivesTheBridgeToTheDesktopsBrowser: a lent desktop's bridge flags go to its browser app, last, and to
// nothing else; apps that cannot be read refuse the desk.
func TestWithAppArgsGivesTheBridgeToTheDesktopsBrowser(t *testing.T) {
	apps := `[["wm",["/usr/bin/openbox"]],["browser",["/bin/sh","-c","x","sh","--","/opt/google/chrome/chrome","file:///tmp/desk/s.html"]],["terminal",["/usr/bin/xterm"]]]`
	got, err := withAppArgs([]string{"/usr/bin/ov-desk", "desk-display", "1280", "800", apps}, "browser", []string{"--proxy-server=http://169.254.240.1:4000", "--disable-quic"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got[:4], []string{"/usr/bin/ov-desk", "desk-display", "1280", "800"}) {
		t.Fatalf("the program changed: %q", got)
	}
	parsed, err := deskdisplay.ParseApps(got[4])
	if err != nil || len(parsed) != 3 {
		t.Fatalf("apps %q: %v", got[4], err)
	}
	if b := parsed[1].Argv; b[len(b)-2] != "--proxy-server=http://169.254.240.1:4000" || b[len(b)-1] != "--disable-quic" || b[5] != "/opt/google/chrome/chrome" {
		t.Fatalf("browser argv %q", b)
	}
	if !slices.Equal(parsed[0].Argv, []string{"/usr/bin/openbox"}) || !slices.Equal(parsed[2].Argv, []string{"/usr/bin/xterm"}) {
		t.Fatalf("another app got the flags: %+v", parsed)
	}
	for _, bad := range [][]string{{"apps-only"}, {"/usr/bin/ov-desk", "not json"}, {"/usr/bin/ov-desk", `[["browser"]]`}} {
		if _, err := withAppArgs(bad, "browser", []string{"--x"}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// deskProbe runs in a lent desktop's sandbox with the system's Python: it finds its bridge only in the browser app's
// --proxy-server (as the desktop's browser does), then tries every other way out a program in the desktop could take.
const deskProbe = `
import json, socket, sys
out = {}
apps = json.loads(sys.argv[-1])
proxy = [a for n, argv in apps if n == "browser" for a in argv if a.startswith("--proxy-server=http://")]
host, port = proxy[0].split("//", 1)[1].rsplit(":", 1) if proxy else ("", "0")
def tcp(name, addr, fam=socket.AF_INET):
    try:
        with socket.socket(fam, socket.SOCK_STREAM) as s:
            s.settimeout(3)
            s.connect(addr)
            out[name] = "reached:" + s.recv(16).decode(errors="replace").strip()
    except Exception as e:
        out[name] = type(e).__name__
def udp(name, addr, payload):
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
            s.settimeout(2)
            s.connect(addr)
            s.send(payload)
            s.recv(512)
            out[name] = "reached"
    except Exception as e:
        out[name] = type(e).__name__
if proxy:
    tcp("bridge", (host, int(port)))
    tcp("gateway other port", (host, 22))
    udp("gateway udp", (host, int(port)), b"x")
tcp("direct https", ("1.1.1.1", 443))
tcp("direct http", ("9.9.9.9", 80))
tcp("direct ipv6", ("2606:4700:4700::1111", 443, 0, 0), socket.AF_INET6)
try:
    socket.getaddrinfo("example.com", 443)
    out["dns lookup"] = "reached"
except Exception as e:
    out["dns lookup"] = type(e).__name__
udp("dns udp", ("1.1.1.1", 53), bytes.fromhex("abcd01000001000000000000076578616d706c6503636f6d0000010001"))
udp("quic", ("1.1.1.1", 443), b"\xc0\x00\x00\x00\x01" + bytes(1195))
udp("webrtc stun", ("74.125.250.129", 19302), bytes.fromhex("000100002112a442") + bytes(12))
with open(4, "w") as f:
    json.dump(out, f)
`

// TestLentDesktopReachesOnlyItsBridge: a lent cloud desktop (desk-sandbox --link-egress-desk, no --egress public) gets
// a network of its own, and every program in it reaches its plan's bridge and nothing else: no direct TCP or IPv6, no
// DNS (by name or UDP), no QUIC, no WebRTC UDP, nothing else on the host. The bridge's address reaches only the
// desktop's browser app. Needs root, ip, nsenter, nft, IPv4 forwarding and python3.
func TestLentDesktopReachesOnlyItsBridge(t *testing.T) {
	cfg := deskConfig(t)
	if _, err := egressReady(); errors.Is(err, errEgressTool) {
		t.Skip(err)
	}
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("no /usr/bin/python3 to probe the desk with")
	}
	cfg.Egress = config.EgressPublic
	p := newDeskPipes(t)
	reached := make(chan struct{}, 8)
	proxy := func(gateway string) (string, func(), error) {
		l, err := net.Listen("tcp", net.JoinHostPort(gateway, "0"))
		if err != nil {
			return "", nil, err
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				reached <- struct{}{}
				_, _ = io.WriteString(c, "bridge\n")
				c.Close()
			}
		}()
		return l.Addr().String(), func() { l.Close() }, nil
	}
	apps := `[["browser",["/opt/google/chrome/chrome"]],["terminal",["/usr/bin/xterm"]]]`
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := RunDesk(ctx, cfg, DeskSpec{Argv: []string{"/usr/bin/python3", "-I", "-S", "-c", deskProbe, apps},
			Env: []string{"PATH=/usr/bin:/bin", "HOME=/tmp/desk"}, Proxy: proxy, ProxyApp: "browser",
			MemBytes: 128 << 20, CPUMillis: 500, DiskBytes: 16 << 20, Pids: 32, In: p.in, Out: p.out})
		done <- err
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	p.out.Close()
	raw, _ := io.ReadAll(p.answer)
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("the probe said %q: %v", raw, err)
	}
	if got["bridge"] != "reached:bridge" || len(reached) == 0 {
		t.Fatalf("the desktop did not reach its bridge: %v", got)
	}
	for _, way := range []string{"gateway other port", "gateway udp", "direct https", "direct http", "direct ipv6",
		"dns lookup", "dns udp", "quic", "webrtc stun"} {
		if v, ok := got[way]; !ok || strings.HasPrefix(v, "reached") {
			t.Errorf("%s: %q, want refused (all: %v)", way, v, got)
		}
	}
}
