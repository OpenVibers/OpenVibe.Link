package egress

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A browser desk's first open loads a page through the person's own computer: the desk's proxy (Bridge, as Chrome
// sees it with --proxy-server) → the relay → that computer's exit (Endpoint), which asks Network to confirm the
// session → the site. 12-13: every page on a placed desk failed with ERR_TUNNEL_CONNECTION_FAILED, because Network's
// open reply names the exit node_id and Link read only link_id, so the exit refused every session.
func TestDeskFirstOpenLoadsAPage(t *testing.T) {
	const session, node = "les_01M9S6B720M293N765ZNM8AZ", "lnk_01M78BBJ86HVWY7Y66DJ394G"
	credential := strings.Repeat("c", 43)
	page := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "<!doctype html><title>Example Domain</title><h1>Example Domain</h1>")
	}
	secure, plain := httptest.NewTLSServer(http.HandlerFunc(page)), httptest.NewServer(http.HandlerFunc(page))
	defer secure.Close()
	defer plain.Close()

	// Network's open, the shape of server/link/egress.js open(): node_id, and the owner's settings spread in.
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if r.URL.Path != "/api/v1/link-egress/open" || b["session_id"] != session || b["credential"] != credential || b["link_id"] != node {
			w.WriteHeader(403)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": session, "node_id": node, "expires_at": time.Now().Add(time.Minute).UnixMilli(),
			"egress_via_link": true, "offline_choice": "wait", "monthly_bytes": 1 << 30, "excluded_sites": []string{}, "site_routes": []any{}})
	}))
	defer network.Close()

	budget, err := NewBudget(filepath.Join(t.TempDir(), "usage"))
	if err != nil {
		t.Fatal(err)
	}
	sites := map[string]string{"example.com:443": strings.TrimPrefix(secure.URL, "https://"), "example.com:80": strings.TrimPrefix(plain.URL, "http://")}
	endpoint := &Endpoint{Client: &Client{Base: network.URL}, Link: node, Budget: budget, Pause: func() bool { return false },
		Dial: func(ctx context.Context, address string) (net.Conn, error) {
			to, ok := sites[address]
			if !ok {
				t.Errorf("the exit dialled %s", address)
				return nil, net.ErrClosed
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", to)
		}}
	// httptest's Close does not wait for a hijacked (WebSocket) handler, and the exit still counts the last bytes of a
	// closing tunnel (TLS close_notify) into the usage file. Without this wait that write raced t.TempDir's removal
	// and CI failed with "TempDir RemoveAll cleanup: directory not empty".
	var tunnels sync.WaitGroup
	exit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tunnels.Add(1)
		defer tunnels.Done()
		endpoint.ServeHTTP(w, r)
	}))
	defer exit.Close()
	// Runs after the browser has closed its connections (deferred later, so run earlier): every tunnel on the
	// person's computer must end once the desk lets go of it.
	defer func() {
		ended := make(chan struct{})
		go func() { tunnels.Wait(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Error("a tunnel on the person's computer stayed open after the desk closed its connections")
		}
	}()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Offline "wait": a refused relay must show as a failure here, never be hidden by OpenVibe's own address.
	server := Bridge(ctx, listener, Plan{Mode: "link", Relay: "ws" + strings.TrimPrefix(exit.URL, "http") + "/__ov_egress",
		Session: session, Credential: credential, Offline: "wait"}, func(context.Context, string) (net.Conn, error) {
		t.Error("the desk went direct instead of through the person's computer")
		return nil, net.ErrClosed
	})
	defer server.Close()

	proxy, _ := url.Parse("http://" + listener.Addr().String())
	trust := secure.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	browser := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy),
		TLSClientConfig: &tls.Config{RootCAs: trust, ServerName: "example.com"}}}
	defer browser.CloseIdleConnections()
	for _, address := range []string{"https://example.com/", "http://example.com/"} {
		resp, err := browser.Get(address)
		if err != nil {
			t.Fatalf("open %s: %v", address, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(body), "Example Domain") {
			t.Fatalf("open %s: status %d, page %q", address, resp.StatusCode, body)
		}
	}
}

// Network's open reply names the exit node_id; a reply for another exit is still refused.
func TestOpenReadsNetworksNodeID(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply map[string]any
		ok    bool
	}{
		{"node_id", map[string]any{"node_id": "lnk_a"}, true},
		{"older link_id", map[string]any{"link_id": "lnk_a"}, true},
		{"another exit", map[string]any{"node_id": "lnk_b"}, false},
		{"no exit named", map[string]any{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.reply["session_id"], tc.reply["egress_via_link"], tc.reply["expires_at"] = "s", true, time.Now().Add(time.Minute).UnixMilli()
				_ = json.NewEncoder(w).Encode(tc.reply)
			}))
			defer network.Close()
			_, err := (&Client{Base: network.URL}).Open(context.Background(), "s", strings.Repeat("c", 43), "lnk_a")
			if (err == nil) != tc.ok {
				t.Fatalf("err %v, want ok %v", err, tc.ok)
			}
		})
	}
}
