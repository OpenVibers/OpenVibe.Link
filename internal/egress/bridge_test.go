package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func echoDial(_ context.Context, _ string) (net.Conn, error) {
	a, b := net.Pipe()
	go func() { defer b.Close(); _, _ = io.Copy(b, b) }()
	return a, nil
}
func proxyConnect(t *testing.T, address string) (net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	return proxyConnectHost(t, address, "web.example:443")
}
func proxyConnectHost(t *testing.T, address, target string) (net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	c, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	br := bufio.NewReader(c)
	r, err := http.ReadResponse(br, nil)
	if err != nil {
		c.Close()
		t.Fatal(err)
	}
	return c, br, r
}
func fakeRelay(t *testing.T, session, credential string) (string, chan string) {
	t.Helper()
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["credential"] != credential || b["session_id"] != session {
			w.WriteHeader(403)
			return
		}
		_ = json.NewEncoder(w).Encode(Grant{Session: session, Link: "n", Enabled: true, Cap: 100000, Expires: time.Now().Add(time.Minute).UnixMilli()})
	}))
	t.Cleanup(network.Close)
	budget, _ := NewBudget(filepath.Join(t.TempDir(), "usage"))
	targets := make(chan string, 4)
	endpoint := httptest.NewServer(&Endpoint{Client: &Client{Base: network.URL}, Link: "n", Budget: budget, Pause: func() bool { return false }, Dial: func(ctx context.Context, s string) (net.Conn, error) { targets <- s; return echoDial(ctx, s) }})
	t.Cleanup(endpoint.Close)
	return "ws" + strings.TrimPrefix(endpoint.URL, "http") + "/__ov_egress", targets
}
func bridgeListener(t *testing.T, plan Plan, directDial func(context.Context, string) (net.Conn, error)) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	server := Bridge(ctx, listener, plan, directDial)
	return listener.Addr().String(), func() { server.Close(); cancel() }
}
func TestBridgeThroughNodeAndCapClosesTheTunnel(t *testing.T) {
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["credential"] != strings.Repeat("c", 43) {
			w.WriteHeader(403)
			return
		}
		_ = json.NewEncoder(w).Encode(Grant{Session: "s", Link: "n", Enabled: true, Cap: 4, Expires: time.Now().Add(time.Minute).UnixMilli()})
	}))
	defer network.Close()
	budget, _ := NewBudget(filepath.Join(t.TempDir(), "usage"))
	targets := make(chan string, 1)
	endpoint := httptest.NewServer(&Endpoint{Client: &Client{Base: network.URL}, Link: "n", Budget: budget, Pause: func() bool { return false }, Dial: func(ctx context.Context, s string) (net.Conn, error) { targets <- s; return echoDial(ctx, s) }})
	defer endpoint.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := Bridge(ctx, listener, Plan{Mode: "link", Relay: "ws" + strings.TrimPrefix(endpoint.URL, "http") + "/__ov_egress", Session: "s", Credential: strings.Repeat("c", 43), Offline: "wait"})
	defer server.Close()
	conn, br, response := proxyConnect(t, listener.Addr().String())
	defer conn.Close()
	if response.StatusCode != 200 {
		t.Fatal("bridge failed")
	}
	if <-targets != "web.example:443" {
		t.Fatal("destination was resolved before reaching Link")
	}
	_, _ = conn.Write([]byte("ab"))
	echo := make([]byte, 2)
	if _, err = io.ReadFull(br, echo); err != nil || string(echo) != "ab" {
		t.Fatal("bridge did not carry bytes")
	}
	// Two bytes each way consumed the whole allowance; no fifth byte may leave the device.
	_, _ = conn.Write([]byte("x"))
	if _, err = br.ReadByte(); err == nil {
		t.Fatal("spent bandwidth did not close tunnel")
	}
}
func TestBridgeOfflineChoicesAndAuthorizationFailures(t *testing.T) {
	for _, tc := range []struct {
		name, choice string
		status, want int
		direct       bool
	}{{"offline fallback", "openvibe", 503, 200, true}, {"offline wait", "wait", 503, 503, false}, {"authorization refused", "openvibe", 403, 503, false}} {
		t.Run(tc.name, func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status) }))
			defer remote.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			var used atomic.Bool
			server := Bridge(ctx, listener, Plan{Mode: "link", Relay: "ws" + strings.TrimPrefix(remote.URL, "http"), Offline: tc.choice}, func(ctx context.Context, s string) (net.Conn, error) { used.Store(true); return echoDial(ctx, s) })
			defer server.Close()
			conn, _, response := proxyConnect(t, listener.Addr().String())
			conn.Close()
			if response.StatusCode != tc.want || used.Load() != tc.direct {
				t.Fatalf("status %d, direct %v", response.StatusCode, used.Load())
			}
		})
	}
}

func TestBridgeRouteLinkWhileMainDirect(t *testing.T) {
	credential := strings.Repeat("r", 43)
	relay, targets := fakeRelay(t, "route-session", credential)
	var direct atomic.Bool
	address, closeBridge := bridgeListener(t, Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "link", Relay: relay, Session: "route-session", Credential: credential}}}, func(ctx context.Context, s string) (net.Conn, error) { direct.Store(true); return echoDial(ctx, s) })
	defer closeBridge()
	conn, _, response := proxyConnect(t, address)
	defer conn.Close()
	if response.StatusCode != 200 {
		t.Fatalf("route link status %d", response.StatusCode)
	}
	if direct.Load() {
		t.Fatal("main direct mode dialed directly despite the link route")
	}
	if got := <-targets; got != "web.example:443" {
		t.Fatalf("route relay dialed %s", got)
	}
}

func TestBridgeRouteSubdomainMatches(t *testing.T) {
	credential := strings.Repeat("r", 43)
	relay, targets := fakeRelay(t, "route-session", credential)
	var direct atomic.Bool
	address, closeBridge := bridgeListener(t, Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "link", Relay: relay, Session: "route-session", Credential: credential}}}, func(ctx context.Context, s string) (net.Conn, error) { direct.Store(true); return echoDial(ctx, s) })
	defer closeBridge()
	conn, _, response := proxyConnectHost(t, address, "sub.web.example:443")
	defer conn.Close()
	if response.StatusCode != 200 {
		t.Fatalf("subdomain route status %d", response.StatusCode)
	}
	if direct.Load() {
		t.Fatal("subdomain dialed directly despite the parent route")
	}
	if got := <-targets; got != "sub.web.example:443" {
		t.Fatalf("route relay dialed %s", got)
	}
}

func TestBridgeExcludedWinsOverRoute(t *testing.T) {
	credential := strings.Repeat("r", 43)
	relay, targets := fakeRelay(t, "route-session", credential)
	var direct atomic.Bool
	address, closeBridge := bridgeListener(t, Plan{Mode: "link", Relay: relay, Session: "main-session", Credential: credential, Offline: "wait", Excluded: []string{"web.example"}, Routes: []Route{{Site: "web.example", Mode: "link", Relay: relay, Session: "route-session", Credential: credential}}}, func(ctx context.Context, s string) (net.Conn, error) { direct.Store(true); return echoDial(ctx, s) })
	defer closeBridge()
	conn, _, response := proxyConnect(t, address)
	defer conn.Close()
	if response.StatusCode != 200 {
		t.Fatalf("excluded status %d", response.StatusCode)
	}
	if !direct.Load() {
		t.Fatal("excluded site did not dial directly")
	}
	select {
	case got := <-targets:
		t.Fatalf("excluded site reached the relay for %s", got)
	default:
	}
}

func TestBridgeRouteWaitAnswers503(t *testing.T) {
	var direct atomic.Bool
	address, closeBridge := bridgeListener(t, Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "wait"}}}, func(ctx context.Context, s string) (net.Conn, error) { direct.Store(true); return echoDial(ctx, s) })
	defer closeBridge()
	conn, _, response := proxyConnect(t, address)
	defer conn.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != 503 || !strings.Contains(string(body), "Your computer is unavailable.") {
		t.Fatalf("wait route status %d body %q", response.StatusCode, body)
	}
	if direct.Load() {
		t.Fatal("wait route dialed directly")
	}
}

func TestMatchRoutePrefersLongestSite(t *testing.T) {
	routes := []Route{{Site: "example", Mode: "direct"}, {Site: "web.example", Mode: "wait"}, {Site: "other.example", Mode: "bogus"}}
	if got := matchRoute(routes, "sub.web.example"); got == nil || got.Site != "web.example" {
		t.Fatalf("longest match = %v", got)
	}
	if got := matchRoute(routes, "www.other.example"); got == nil || got.Site != "example" {
		t.Fatalf("parent route should cover a bogus child route, got %v", got)
	}
	if got := matchRoute([]Route{{Site: "other.example", Mode: "bogus"}}, "www.other.example"); got != nil {
		t.Fatalf("unknown mode matched %v", got)
	}
	if got := matchRoute(routes, "unrelated.test"); got != nil {
		t.Fatalf("unrelated host matched %v", got)
	}
}
