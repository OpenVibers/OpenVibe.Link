package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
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
	return fakeRelayDial(t, session, credential, echoDial)
}
func fakeRelayDial(t *testing.T, session, credential string, upstream DialFunc) (string, chan string) {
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
	endpoint := httptest.NewServer(&Endpoint{Client: &Client{Base: network.URL}, Link: "n", Budget: budget, Pause: func() bool { return false }, Dial: func(ctx context.Context, s string) (net.Conn, error) {
		select {
		case targets <- s:
		default:
		}
		return upstream(ctx, s)
	}})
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

type fakeTokens struct{}

func (fakeTokens) Token(context.Context) (credentials.Secret, error) {
	return credentials.NewSecret("t"), nil
}

func TestOpenAcceptsRealGrantReply(t *testing.T) {
	// Network's real reply: node_id (never link_id), and a per-site route session opens while the
	// main switch is off (egress_via_link false) because its site rule is the explicit choice.
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": "route-session", "node_id": "lnk_node", "expires_at": time.Now().Add(time.Minute).UnixMilli(), "egress_via_link": false, "monthly_bytes": 1000, "site_routes": []map[string]string{{"site": "web.example", "via": "home"}}})
	}))
	defer network.Close()
	client := &Client{Base: network.URL}
	if _, err := client.Open(context.Background(), "route-session", strings.Repeat("c", 43), "lnk_node"); err != nil {
		t.Fatalf("real grant reply refused: %v", err)
	}
	if _, err := client.Open(context.Background(), "route-session", strings.Repeat("c", 43), "lnk_other"); err == nil {
		t.Fatal("grant for a different node accepted")
	}
}

func deskClient(t *testing.T, plan Plan) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(plan) }))
	t.Cleanup(server.Close)
	return &Client{Base: server.URL, Tokens: fakeTokens{}}
}

func TestDeskWaitKeepsDirectCoverage(t *testing.T) {
	credential := strings.Repeat("r", 43)
	relay := "wss://relay.openvibe.link/__ov_egress"
	if _, err := deskClient(t, Plan{Mode: "wait", Excluded: []string{"web.example"}}).Desk(context.Background(), "desk-1"); err != nil {
		t.Fatalf("wait with an excluded site aborted the desk: %v", err)
	}
	if _, err := deskClient(t, Plan{Mode: "wait", Routes: []Route{{Site: "web.example", Mode: "direct"}}}).Desk(context.Background(), "desk-1"); err != nil {
		t.Fatalf("wait with a direct route aborted the desk: %v", err)
	}
	if _, err := deskClient(t, Plan{Mode: "wait"}).Desk(context.Background(), "desk-1"); err == nil {
		t.Fatal("wait with no direct coverage launched a desk")
	}
	// The main switch off (direct) must not hide a per-site link route to an online machine.
	plan, err := deskClient(t, Plan{Mode: "direct", Routes: []Route{{Site: "web.example", Mode: "link", Relay: relay, Session: "s", Credential: credential}}}).Desk(context.Background(), "desk-1")
	if err != nil || len(plan.Routes) != 1 {
		t.Fatalf("direct plan with a link route: %v %+v", err, plan)
	}
}

func TestDeskDecodesMaximumPlan(t *testing.T) {
	credential := strings.Repeat("r", 43)
	plan := Plan{Mode: "direct"}
	for i := 0; i < 100; i++ {
		plan.Routes = append(plan.Routes, Route{Site: fmt.Sprintf("site-%03d.example", i), Mode: "link", Relay: "wss://relay.openvibe.link/__ov_egress", Session: fmt.Sprintf("session-%03d-padding-padding", i), Credential: credential, Device: fmt.Sprintf("lnk_device-%03d", i), DeviceName: "A very long device name for rule padding, with the person's full machine label"})
	}
	raw, _ := json.Marshal(plan)
	if len(raw) <= 32<<10 {
		t.Fatalf("maximum plan is only %d bytes; test no longer covers the old cap", len(raw))
	}
	got, err := deskClient(t, plan).Desk(context.Background(), "desk-1")
	if err != nil || len(got.Routes) != 100 {
		t.Fatalf("maximum plan: err %v routes %d", err, len(got.Routes))
	}
}

func httpDial(_ context.Context, _ string) (net.Conn, error) {
	a, b := net.Pipe()
	go func() {
		defer b.Close()
		_, _ = http.ReadRequest(bufio.NewReader(b))
		_, _ = io.WriteString(b, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	}()
	return a, nil
}

func proxyHTTP(t *testing.T, address string) (int, string) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(mustURL(address))}, Timeout: 3 * time.Second}
	resp, err := client.Get("http://web.example/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func mustURL(address string) *url.URL {
	u, err := url.Parse("http://" + address)
	if err != nil {
		panic(err)
	}
	return u
}

func TestBridgeHTTPDirectRoute(t *testing.T) {
	address, closeBridge := bridgeListener(t, Plan{Mode: "wait", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "direct"}}}, httpDial)
	defer closeBridge()
	status, body := proxyHTTP(t, address)
	if status != 200 || body != "ok" {
		t.Fatalf("plain HTTP via direct route: %d %q", status, body)
	}
}

func fakeScopeRelay(t *testing.T, grant Grant) (string, chan string) {
	t.Helper()
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(grant)
	}))
	t.Cleanup(network.Close)
	budget, _ := NewBudget(filepath.Join(t.TempDir(), "usage"))
	targets := make(chan string, 4)
	endpoint := httptest.NewServer(&Endpoint{Client: &Client{Base: network.URL}, Link: "n", Budget: budget, Pause: func() bool { return false }, Dial: func(ctx context.Context, s string) (net.Conn, error) { targets <- s; return echoDial(ctx, s) }})
	t.Cleanup(endpoint.Close)
	return "ws" + strings.TrimPrefix(endpoint.URL, "http") + "/__ov_egress", targets
}

func TestExitEnforcesCurrentSiteScope(t *testing.T) {
	credential := strings.Repeat("c", 43)
	// Network resolves "home" to the approved device in the grant (Network#1572): here, this exit "n".
	base := Grant{Session: "s", Node: "n", Enabled: false, Cap: 100000, Expires: time.Now().Add(time.Minute).UnixMilli(), SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n"}}}
	// In scope: the route session may reach its ruled site.
	relay, targets := fakeScopeRelay(t, base)
	address, closeBridge := bridgeListener(t, Plan{Mode: "link", Relay: relay, Session: "s", Credential: credential, Offline: "wait"}, nil)
	conn, _, response := proxyConnect(t, address)
	conn.Close()
	closeBridge()
	if response.StatusCode != 200 {
		t.Fatalf("in-scope site refused at the exit: %d", response.StatusCode)
	}
	<-targets
	// Excluded: even with a matching route, an excluded site never goes through the exit.
	excluded := base
	excluded.Excluded = []string{"web.example"}
	relay2, targets2 := fakeScopeRelay(t, excluded)
	address2, closeBridge2 := bridgeListener(t, Plan{Mode: "link", Relay: relay2, Session: "s", Credential: credential, Offline: "wait"}, nil)
	defer closeBridge2()
	conn2, _, response2 := proxyConnect(t, address2)
	defer conn2.Close()
	if response2.StatusCode == 200 {
		t.Fatal("excluded site went through the exit")
	}
	select {
	case got := <-targets2:
		t.Fatalf("excluded site dialed at the exit: %s", got)
	default:
	}
	// Out of scope: a route session cannot reach an unruled site through the exit.
	relay3, targets3 := fakeScopeRelay(t, base)
	address3, closeBridge3 := bridgeListener(t, Plan{Mode: "link", Relay: relay3, Session: "s", Credential: credential, Offline: "wait"}, nil)
	defer closeBridge3()
	conn3, _, response3 := proxyConnectHost(t, address3, "other.example:443")
	defer conn3.Close()
	if response3.StatusCode == 200 {
		t.Fatal("unruled site went through a route session's exit")
	}
	select {
	case got := <-targets3:
		t.Fatalf("unruled site dialed at the exit: %s", got)
	default:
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

// Link#257 FIX 2: the winning site rule decides at the exit even when the main
// switch is on; excluded beats every rule; removal falls back to the switch.
func TestExitAllowedWinningRule(t *testing.T) {
	base := Grant{Session: "s", Node: "n1", Enabled: true}
	cases := []struct {
		name  string
		grant Grant
		addr  string
		want  bool
	}{
		{"global on, no rule", base, "web.example:443", true},
		{"global on, openvibe winner refused", Grant{Enabled: true, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "openvibe"}}}, "web.example:443", false},
		{"global on, home resolved to this machine allowed", Grant{Enabled: true, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n1"}}}, "web.example:443", true},
		{"global on, this-machine winner allowed", Grant{Enabled: true, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n1"}}}, "sub.web.example:443", true},
		{"global on, other-machine winner refused", Grant{Enabled: true, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n2"}}}, "web.example:443", false},
		{"more-specific openvibe beats parent home", Grant{Enabled: true, Node: "n1", SiteRoutes: []SiteRoute{{Site: "example", Via: "n1"}, {Site: "web.example", Via: "openvibe"}}}, "web.example:443", false},
		{"excluded beats home winner", Grant{Enabled: true, Node: "n1", Excluded: []string{"web.example"}, SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n1"}}}, "web.example:443", false},
		{"global off, rule removed", Grant{Enabled: false, Node: "n1"}, "web.example:443", false},
		{"global off, home winner kept", Grant{Enabled: false, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n1"}}}, "web.example:443", true},
		// Review 12-22 (2): Network main sends "home" unresolved; it is the owner's own address and
		// exits at this approved device, on a main or a site grant. A resolved "home" names one device
		// (Network#1572), and "none" (no machine online) names none.
		{"main grant, unresolved home allowed", Grant{Enabled: true, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "home"}}}, "web.example:443", true},
		{"site grant, unresolved home allowed", Grant{Enabled: false, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "home"}}}, "web.example:443", true},
		{"unresolved home for another device refused", Grant{Enabled: true, Node: "n2", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "home"}}}, "web.example:443", false},
		{"excluded beats unresolved home", Grant{Enabled: true, Node: "n1", Excluded: []string{"web.example"}, SiteRoutes: []SiteRoute{{Site: "web.example", Via: "home"}}}, "web.example:443", false},
		{"site grant, home resolved to another machine refused", Grant{Enabled: false, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n2"}}}, "web.example:443", false},
		{"home resolved to none refused", Grant{Enabled: true, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "none"}}}, "web.example:443", false},
		{"grant for another device refused", Grant{Enabled: true, Node: "n2", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n1"}}}, "web.example:443", false},
	}
	for _, tc := range cases {
		if got := exitAllowed(tc.grant, "n1", tc.addr); got != tc.want {
			t.Fatalf("%s: exitAllowed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Link#257 FIX 3: malformed desk plans are refused whole.
func TestValidatePlanRejectsInvalid(t *testing.T) {
	cred := strings.Repeat("r", 43)
	valid := Plan{Mode: "link", Session: "s", Credential: cred, Relay: "wss://n.openvibe.link/__ov_egress", Routes: []Route{{Site: "a.example", Mode: "direct"}, {Site: "b.example", Mode: "wait"}}}
	if err := validatePlan(&valid); err != nil {
		t.Fatalf("valid plan refused: %v", err)
	}
	bads := map[string]Plan{
		"unknown mode":            {Mode: "bogus"},
		"negative cap":            {Mode: "direct", Cap: -1},
		"unknown offline":         {Mode: "direct", Offline: "sideways"},
		"empty excluded entry":    {Mode: "direct", Excluded: []string{""}},
		"duplicate site":          {Mode: "direct", Routes: []Route{{Site: "a.example", Mode: "direct"}, {Site: "A.Example.", Mode: "wait"}}},
		"direct route with relay": {Mode: "direct", Routes: []Route{{Site: "a.example", Mode: "direct", Relay: "wss://n.openvibe.link/__ov_egress", Credential: cred}}},
		"link route no session":   {Mode: "direct", Routes: []Route{{Site: "a.example", Mode: "link", Relay: "wss://n.openvibe.link/__ov_egress", Credential: cred}}},
		"link route bad relay":    {Mode: "direct", Routes: []Route{{Site: "a.example", Mode: "link", Session: "s", Relay: "https://n.openvibe.link/__ov_egress", Credential: cred}}},
		"site with scheme":        {Mode: "direct", Routes: []Route{{Site: "https://a.example", Mode: "direct"}}},
		"link main no session":    {Mode: "link", Relay: "wss://n.openvibe.link/__ov_egress", Credential: cred},
	}
	for name, p := range bads {
		if err := validatePlan(&p); err == nil {
			t.Fatalf("%s: invalid plan accepted", name)
		}
	}
}

// Network#1572: when the grant stops covering the dialed host (rule removed
// or site excluded), the exit closes the EXISTING connection at its next
// re-open check, not only future dials.
func TestExitClosesExistingConnectionWhenGrantRevokesHost(t *testing.T) {
	credential := strings.Repeat("c", 43)
	grant := &atomic.Pointer[Grant]{}
	initial := Grant{Session: "s", Node: "n", Enabled: true, Cap: 100000, Expires: time.Now().Add(2 * time.Minute).UnixMilli()}
	grant.Store(&initial)
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(grant.Load())
	}))
	defer network.Close()
	budget, _ := NewBudget(filepath.Join(t.TempDir(), "usage"))
	endpoint := httptest.NewServer(&Endpoint{Client: &Client{Base: network.URL}, Link: "n", Budget: budget, Pause: func() bool { return false }, Dial: func(ctx context.Context, s string) (net.Conn, error) { return echoDial(ctx, s) }})
	defer endpoint.Close()
	relay := "ws" + strings.TrimPrefix(endpoint.URL, "http") + "/__ov_egress"
	address, closeBridge := bridgeListener(t, Plan{Mode: "link", Relay: relay, Session: "s", Credential: credential, Offline: "wait"}, nil)
	defer closeBridge()
	conn, _, response := proxyConnect(t, address)
	defer conn.Close()
	if response.StatusCode != 200 {
		t.Fatalf("in-scope tunnel refused at the exit: %d", response.StatusCode)
	}
	// The site stops being covered (excluded): the open tunnel must die.
	revoked := initial
	revoked.Excluded = []string{"web.example"}
	grant.Store(&revoked)
	_ = conn.SetReadDeadline(time.Now().Add(12 * time.Second))
	buf := make([]byte, 1)
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("existing tunnel still readable after the grant excluded its host")
	}
}

// tickBridge runs a Bridge whose plan refresh the test drives. tick returns only once the refresh
// it started has been applied: the loop takes the second send only after the first refresh returned.
// Its desk is a Network that keeps credentials stable across reads (Network#1572), so every plan
// may be re-read; TestBridgeKeepsLinkCredentialAgainstRotatingNetwork covers Network main.
func tickBridge(t *testing.T, initial Plan, refresh func() (Plan, error), directDial DialFunc) (string, func()) {
	t.Helper()
	initial.StableCredentials = true
	read := refresh
	refresh = func() (Plan, error) { p, err := read(); p.StableCredentials = true; return p, err }
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ticks := make(chan time.Time)
	server := bridgeWithTicks(ctx, listener, initial, refresh, ticks, directDial)
	t.Cleanup(func() { _ = server.Close(); cancel() })
	return listener.Addr().String(), func() { ticks <- time.Time{}; ticks <- time.Time{} }
}

// planSource is a desk the test can edit while the Bridge runs.
type planSource struct {
	plan atomic.Pointer[Plan]
	err  atomic.Pointer[error]
}

func newPlanSource(p Plan) *planSource {
	s := &planSource{}
	s.set(p)
	return s
}
func (s *planSource) set(p Plan)     { s.plan.Store(&p); s.err.Store(nil) }
func (s *planSource) fail(err error) { s.err.Store(&err) }
func (s *planSource) refresh() (Plan, error) {
	if e := s.err.Load(); e != nil {
		return Plan{}, *e
	}
	return *s.plan.Load(), nil
}

// unavailableRelay answers every WebSocket attempt 503: the computer is not reachable.
func unavailableRelay(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	t.Cleanup(server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

// expectClosed: the tunnel ends (EOF or reset), not merely stays quiet until the deadline.
func expectClosed(t *testing.T, name string, conn net.Conn, br *bufio.Reader) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := br.ReadByte(); err == nil {
		t.Fatalf("%s: tunnel still carries bytes", name)
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatalf("%s: tunnel was not closed", name)
	}
}

// expectOpen: the tunnel still echoes.
func expectOpen(t *testing.T, name string, conn net.Conn, br *bufio.Reader) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte("k")); err != nil {
		t.Fatalf("%s: write: %v", name, err)
	}
	if b, err := br.ReadByte(); err != nil || b != 'k' {
		t.Fatalf("%s: tunnel closed though still served the same way: %v", name, err)
	}
}

func expectRefused(t *testing.T, name, address, target string) {
	t.Helper()
	conn, _, response := proxyConnectHost(t, address, target)
	conn.Close()
	if response.StatusCode != 503 {
		t.Fatalf("%s: %s answered %d, want 503", name, target, response.StatusCode)
	}
}

// Review W5 (3): an open connection follows a plan change on the next refresh even when the desk
// makes no other request (idle and active alike): a removed, reassigned or newly excluded route,
// and an exclusion that ends, close it; a plan that still serves it the same way, including an
// authorized "use OpenVibe's address" fallback, leaves it open.
func TestBridgeRefreshReappliesToOpenConnections(t *testing.T) {
	credA, credB := strings.Repeat("a", 43), strings.Repeat("b", 43)
	relayA, _ := fakeRelay(t, "route-a", credA)
	relayB, _ := fakeRelay(t, "route-b", credB)
	down := unavailableRelay(t)
	routeA := Route{Site: "web.example", Mode: "link", Relay: relayA, Session: "route-a", Credential: credA}
	routed := Plan{Mode: "direct", Offline: "wait", Routes: []Route{routeA}}
	fallback := Plan{Mode: "link", Relay: down, Session: "main", Credential: credA, Offline: "openvibe"}
	cases := []struct {
		name          string
		initial, next Plan
		active, keep  bool
	}{
		{"link idle, unchanged", routed, routed, false, true},
		{"link active, unchanged", routed, routed, true, true},
		{"link idle, route removed", routed, Plan{Mode: "direct", Offline: "wait"}, false, false},
		{"link active, route removed", routed, Plan{Mode: "direct", Offline: "wait"}, true, false},
		{"link, reassigned to another machine", routed, Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "link", Relay: relayB, Session: "route-b", Credential: credB}}}, true, false},
		{"link, same session new credential", routed, Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "link", Relay: relayA, Session: "route-a", Credential: credB}}}, false, false},
		{"link, site now excluded", routed, Plan{Mode: "direct", Offline: "wait", Excluded: []string{"web.example"}, Routes: []Route{routeA}}, true, false},
		{"link, route now waits", routed, Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "wait"}}}, false, false},
		{"direct, exclusion unchanged", Plan{Mode: "link", Relay: relayA, Session: "route-a", Credential: credA, Offline: "wait", Excluded: []string{"web.example"}}, Plan{Mode: "link", Relay: relayA, Session: "route-a", Credential: credA, Offline: "wait", Excluded: []string{"web.example"}}, true, true},
		{"direct, exclusion ended", Plan{Mode: "link", Relay: relayA, Session: "route-a", Credential: credA, Offline: "wait", Excluded: []string{"web.example"}}, Plan{Mode: "link", Relay: relayA, Session: "route-a", Credential: credA, Offline: "wait"}, true, false},
		{"fallback idle, unchanged", fallback, fallback, false, true},
		{"fallback active, unchanged", fallback, fallback, true, true},
		{"fallback, offline choice now wait", fallback, Plan{Mode: "link", Relay: down, Session: "main", Credential: credA, Offline: "wait"}, true, false},
		{"fallback, reassigned", fallback, Plan{Mode: "link", Relay: down, Session: "main", Credential: credB, Offline: "openvibe"}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := newPlanSource(tc.initial)
			address, tick := tickBridge(t, tc.initial, source.refresh, echoDial)
			conn, br, response := proxyConnect(t, address)
			defer conn.Close()
			if response.StatusCode != 200 {
				t.Fatalf("tunnel refused: %d", response.StatusCode)
			}
			if tc.active {
				expectOpen(t, "before the refresh", conn, br)
			}
			source.set(tc.next)
			tick()
			if tc.keep {
				expectOpen(t, tc.name, conn, br)
			} else {
				expectClosed(t, tc.name, conn, br)
			}
		})
	}
}

// slowHTTPDial is an origin that answers headers and part of the body, then holds the rest
// until the connection closes; got receives once the request arrived.
func slowHTTPDial(got chan<- struct{}) DialFunc {
	return func(_ context.Context, _ string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			_, _ = http.ReadRequest(bufio.NewReader(b))
			_, _ = io.WriteString(b, "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nab")
			got <- struct{}{}
			_, _ = io.Copy(io.Discard, b)
		}()
		return a, nil
	}
}

// Review W5 (3): plain HTTP requests are tracked like CONNECT tunnels: a response still being
// read through a route that was removed or reassigned is cut on the next refresh.
func TestBridgeRefreshCutsPlainHTTPInFlight(t *testing.T) {
	cred := strings.Repeat("a", 43)
	for _, tc := range []struct {
		name          string
		initial, next func(relay string) Plan
		viaLink       bool
	}{
		{"direct route removed", func(string) Plan {
			return Plan{Mode: "wait", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "direct"}}}
		},
			func(string) Plan { return Plan{Mode: "wait", Offline: "wait"} }, false},
		{"link route reassigned", func(relay string) Plan {
			return Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "link", Relay: relay, Session: "route-a", Credential: cred}}}
		}, func(relay string) Plan {
			return Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "link", Relay: relay, Session: "route-b", Credential: cred}}}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := make(chan struct{}, 1)
			relay, directDial := "", slowHTTPDial(got)
			if tc.viaLink {
				relay, _ = fakeRelayDial(t, "route-a", cred, slowHTTPDial(got))
				directDial = echoDial
			}
			source := newPlanSource(tc.initial(relay))
			address, tick := tickBridge(t, tc.initial(relay), source.refresh, directDial)
			conn, err := net.DialTimeout("tcp", address, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.WriteString(conn, "GET http://web.example/ HTTP/1.1\r\nHost: web.example\r\n\r\n")
			<-got
			source.set(tc.next(relay))
			tick()
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			// Cut before the Bridge read the origin's headers, the request fails (502); cut while
			// the body streams, the body ends short. Either way it must not hang or complete.
			response, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err == nil {
				if response.StatusCode == 200 {
					_, err = io.ReadAll(response.Body)
					if err == nil {
						t.Fatal("the whole response arrived through a route that was changed")
					}
				}
				response.Body.Close()
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("plain HTTP response was not cut by the refresh")
			}
		})
	}
}

// Review W5 (3): a dial that was still in flight when the refresh landed is checked against the
// plan held when it completes, not the one it started under.
func TestBridgeRefreshAppliesToInFlightDial(t *testing.T) {
	dialing, release := make(chan struct{}), make(chan struct{})
	slowDial := func(ctx context.Context, s string) (net.Conn, error) {
		dialing <- struct{}{}
		<-release
		return echoDial(ctx, s)
	}
	source := newPlanSource(Plan{Mode: "direct", Offline: "wait"})
	address, tick := tickBridge(t, Plan{Mode: "direct", Offline: "wait"}, source.refresh, slowDial)
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(conn, "CONNECT web.example:443 HTTP/1.1\r\nHost: web.example:443\r\n\r\n")
	<-dialing
	source.set(Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "wait"}}})
	tick()
	close(release)
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 503 {
		t.Fatalf("a dial that finished after its route changed to wait was served: %d", response.StatusCode)
	}
}

// Review W5 (2): a refresh that fails (refused, unreachable) drops every direct path the old plan
// had, open or new: excluded sites, direct routes, the direct main mode and the "use OpenVibe's
// address" fallback. Link routes stay (the exit re-checks them with Network); wait routes still wait.
func TestBridgeRefreshFailureClosesEveryDirectPath(t *testing.T) {
	cred := strings.Repeat("a", 43)
	relay, _ := fakeRelay(t, "route-a", cred)
	down := unavailableRelay(t)
	plan := Plan{Mode: "link", Relay: down, Session: "main", Credential: cred, Offline: "openvibe", Excluded: []string{"excluded.example"},
		Routes: []Route{{Site: "direct.example", Mode: "direct"}, {Site: "link.example", Mode: "link", Relay: relay, Session: "route-a", Credential: cred}, {Site: "wait.example", Mode: "wait"}}}
	var directs atomic.Int32
	source := newPlanSource(plan)
	address, tick := tickBridge(t, plan, source.refresh, func(ctx context.Context, s string) (net.Conn, error) { directs.Add(1); return echoDial(ctx, s) })
	open := map[string]net.Conn{}
	readers := map[string]*bufio.Reader{}
	for _, target := range []string{"excluded.example:443", "direct.example:443", "fallback.example:443", "link.example:443"} {
		conn, br, response := proxyConnectHost(t, address, target)
		defer conn.Close()
		if response.StatusCode != 200 {
			t.Fatalf("%s refused before the outage: %d", target, response.StatusCode)
		}
		open[target], readers[target] = conn, br
	}
	source.fail(errors.New("desk refused"))
	tick()
	for _, target := range []string{"excluded.example:443", "direct.example:443", "fallback.example:443"} {
		expectClosed(t, target, open[target], readers[target])
	}
	expectOpen(t, "link route", open["link.example:443"], readers["link.example:443"])
	before := directs.Load()
	for _, target := range []string{"excluded.example:443", "direct.example:443", "fallback.example:443", "wait.example:443"} {
		expectRefused(t, "after the outage", address, target)
	}
	if directs.Load() != before {
		t.Fatal("a direct dial ran while the desk was refused")
	}
	// A plan Desk accepts again reopens the direct paths.
	source.set(plan)
	tick()
	conn, _, response := proxyConnectHost(t, address, "excluded.example:443")
	conn.Close()
	if response.StatusCode != 200 {
		t.Fatalf("an accepted plan did not restore the excluded site: %d", response.StatusCode)
	}
}

// Review W5 (2): a refreshed plan that Desk rejected is never adopted, even when it has a mode;
// the desk fails closed instead.
func TestBridgeRefreshRefusesPlanDeskRejected(t *testing.T) {
	client := deskClient(t, Plan{Mode: "direct", Offline: "sideways"})
	var directs atomic.Int32
	address, tick := tickBridge(t, Plan{Mode: "direct", Offline: "wait"}, func() (Plan, error) { return client.Desk(context.Background(), "desk-1") },
		func(ctx context.Context, s string) (net.Conn, error) { directs.Add(1); return echoDial(ctx, s) })
	conn, br, response := proxyConnect(t, address)
	defer conn.Close()
	if response.StatusCode != 200 {
		t.Fatalf("direct tunnel refused before the refresh: %d", response.StatusCode)
	}
	tick()
	expectClosed(t, "rejected plan", conn, br)
	before := directs.Load()
	expectRefused(t, "rejected plan", address, "web.example:443")
	if directs.Load() != before {
		t.Fatal("a plan Desk rejected was adopted")
	}
}

// Review W5 (2): a valid plan that waits for the computer (Desk's ErrWaiting) is adopted, not
// treated as a refusal: its own link exceptions keep working and the old routes stop.
func TestBridgeRefreshAdoptsWaitingPlan(t *testing.T) {
	cred := strings.Repeat("a", 43)
	relay, _ := fakeRelay(t, "route-a", cred)
	keep := Route{Site: "keep.example", Mode: "link", Relay: relay, Session: "route-a", Credential: cred}
	initial := Plan{Mode: "link", Relay: relay, Session: "route-a", Credential: cred, Offline: "wait", Routes: []Route{keep}}
	waiting := Plan{Mode: "wait", Offline: "wait", Routes: []Route{keep}}
	if _, err := deskClient(t, Plan{Mode: "wait", Offline: "wait"}).Desk(context.Background(), "desk-1"); !errors.Is(err, ErrWaiting) {
		t.Fatalf("Desk's wait answer is not ErrWaiting: %v", err)
	}
	var waits atomic.Bool
	address, tick := tickBridge(t, initial, func() (Plan, error) {
		if waits.Load() {
			return waiting, ErrWaiting
		}
		return initial, nil
	}, nil)
	kept, keptReader, response := proxyConnectHost(t, address, "keep.example:443")
	defer kept.Close()
	main, mainReader, response2 := proxyConnect(t, address)
	defer main.Close()
	if response.StatusCode != 200 || response2.StatusCode != 200 {
		t.Fatalf("tunnels refused before the refresh: %d %d", response.StatusCode, response2.StatusCode)
	}
	waits.Store(true)
	tick()
	expectOpen(t, "wait plan's link exception", kept, keptReader)
	expectClosed(t, "main route of a waiting plan", main, mainReader)
	expectRefused(t, "waiting plan", address, "web.example:443")
}

// Review W5 (4): a per-site route session stays one when the rules change: a reply that later
// turns the main switch on and drops its rule cannot widen it to the main switch's scope, so the
// connection it carries closes at the next re-check.
func TestExitRouteSessionNeverWidensToMain(t *testing.T) {
	credential := strings.Repeat("c", 43)
	grant := &atomic.Pointer[Grant]{}
	initial := Grant{Session: "s", Node: "n", Enabled: false, Cap: 100000, Expires: time.Now().Add(2 * time.Minute).UnixMilli(), SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n"}}}
	grant.Store(&initial)
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(grant.Load())
	}))
	defer network.Close()
	budget, _ := NewBudget(filepath.Join(t.TempDir(), "usage"))
	endpoint := httptest.NewServer(&Endpoint{Client: &Client{Base: network.URL}, Link: "n", Budget: budget, Pause: func() bool { return false }, Dial: echoDial})
	defer endpoint.Close()
	relay := "ws" + strings.TrimPrefix(endpoint.URL, "http") + "/__ov_egress"
	address, closeBridge := bridgeListener(t, Plan{Mode: "link", Relay: relay, Session: "s", Credential: credential, Offline: "wait"}, nil)
	defer closeBridge()
	conn, _, response := proxyConnect(t, address)
	defer conn.Close()
	if response.StatusCode != 200 {
		t.Fatalf("ruled site refused on its route session: %d", response.StatusCode)
	}
	widened := initial
	widened.Enabled, widened.SiteRoutes = true, nil
	grant.Store(&widened)
	_ = conn.SetReadDeadline(time.Now().Add(12 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("route session still carries bytes")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("a route session whose rule was removed kept its connection under the main switch")
	}
}

// A warm browser's bridge (LateBridge) reaches nothing before a lease binds it: no relay, no site, no byte counted.
// Bound, it carries the lease's plan, and the exit counts against that lease's cap from the first byte.
func TestLateBridgeReachesNothingUntilBoundThenCountsFromTheFirstByte(t *testing.T) {
	asked := make(chan struct{}, 4)
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		_ = json.NewEncoder(w).Encode(Grant{Session: "s", Link: "n", Enabled: true, Cap: 4, Expires: time.Now().Add(time.Minute).UnixMilli()})
	}))
	defer network.Close()
	budget, _ := NewBudget(filepath.Join(t.TempDir(), "usage"))
	targets := make(chan string, 2)
	endpoint := httptest.NewServer(&Endpoint{Client: &Client{Base: network.URL}, Link: "n", Budget: budget, Pause: func() bool { return false }, Dial: func(ctx context.Context, s string) (net.Conn, error) { targets <- s; return echoDial(ctx, s) }})
	defer endpoint.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var direct atomic.Bool
	server, bind := LateBridge(ctx, listener, func(ctx context.Context, s string) (net.Conn, error) { direct.Store(true); return echoDial(ctx, s) })
	defer server.Close()
	conn, _, response := proxyConnect(t, listener.Addr().String())
	conn.Close()
	if response.StatusCode != 503 || direct.Load() || len(asked) != 0 || len(targets) != 0 {
		t.Fatalf("unbound: status %d, direct %v, network asked %d, sites %d", response.StatusCode, direct.Load(), len(asked), len(targets))
	}
	plan := Plan{Mode: "link", Relay: "ws" + strings.TrimPrefix(endpoint.URL, "http") + "/__ov_egress", Session: "s", Credential: strings.Repeat("c", 43), Offline: "wait"}
	if err := bind(plan); err != nil {
		t.Fatal(err)
	}
	conn, br, response := proxyConnect(t, listener.Addr().String())
	defer conn.Close()
	if response.StatusCode != 200 || <-targets != "web.example:443" {
		t.Fatalf("bound: status %d", response.StatusCode)
	}
	_, _ = conn.Write([]byte("ab"))
	echo := make([]byte, 2)
	if _, err = io.ReadFull(br, echo); err != nil || string(echo) != "ab" {
		t.Fatal("bound bridge did not carry bytes")
	}
	// Its first four bytes were the lease's whole allowance: nothing before them went uncounted, nothing after leaves.
	_, _ = conn.Write([]byte("x"))
	if _, err = br.ReadByte(); err == nil {
		t.Fatal("the lease's cap did not close the tunnel")
	}
	if direct.Load() {
		t.Fatal("a bound bridge dialed a site directly")
	}
	if bind(Plan{Mode: "link", Session: "other"}) == nil {
		t.Fatal("a second lease bound the same bridge")
	}
}

// Two warm bridges taken by two leases each carry their own session to the relay; a relay that refuses (the person
// opted out, or their cap is spent) is never answered with a direct route, whatever the offline choice says.
func TestLateBridgesKeepEachLeaseAndItsOptOut(t *testing.T) {
	sessions := make(chan string, 4)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions <- r.Header.Get("X-OV-Session")
		w.WriteHeader(403)
	}))
	defer relay.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var direct atomic.Bool
	dial := func(ctx context.Context, s string) (net.Conn, error) { direct.Store(true); return echoDial(ctx, s) }
	for _, session := range []string{"lease-a", "lease-b"} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		server, bind := LateBridge(ctx, listener, dial)
		defer server.Close()
		if err := bind(Plan{Mode: "link", Relay: "ws" + strings.TrimPrefix(relay.URL, "http"), Session: session, Credential: strings.Repeat("c", 43), Offline: "openvibe"}); err != nil {
			t.Fatal(err)
		}
		conn, _, response := proxyConnect(t, listener.Addr().String())
		conn.Close()
		if got := <-sessions; got != session || response.StatusCode != 503 || direct.Load() {
			t.Fatalf("%s: relay saw %q, status %d, direct %v", session, got, response.StatusCode, direct.Load())
		}
	}
}

// A warm browser's bridge follows its desk's plan once a lease bound it, as a cold desk's bridge does: nothing is
// asked before the bind, then the bound desk (and only it) is re-read, and a route removed while the desk runs closes
// the tunnel already open over it and stops new dials through it.
func TestLateBridgeRefreshesTheBoundDesksPlan(t *testing.T) {
	credential := strings.Repeat("r", 43)
	relay, targets := fakeRelay(t, "route-session", credential)
	// A Network that keeps credentials stable (Network#1572): a plan holding a link credential may be re-read.
	routed := Plan{Mode: "direct", Offline: "wait", StableCredentials: true, Routes: []Route{{Site: "web.example", Mode: "link", Relay: relay, Session: "route-session", Credential: credential}}}
	source := newPlanSource(routed)
	asked := make(chan string, 4)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ticks := make(chan time.Time)
	var direct atomic.Bool
	server, bind := lateBridgeWithTicks(ctx, listener, func(desk string) (Plan, error) { asked <- desk; return source.refresh() },
		func() <-chan time.Time { return ticks }, func(ctx context.Context, s string) (net.Conn, error) { direct.Store(true); return echoDial(ctx, s) })
	t.Cleanup(func() { _ = server.Close(); cancel() })
	address := listener.Addr().String()
	expectRefused(t, "unbound", address, "web.example:443")
	if len(asked) != 0 {
		t.Fatal("an unbound warm bridge asked for a plan")
	}
	if err := bind("desk-s0123456789abcdef", routed); err != nil {
		t.Fatal(err)
	}
	if bind("desk-sfedcba9876543210", routed) == nil {
		t.Fatal("a second lease bound the same bridge")
	}
	conn, br, response := proxyConnect(t, address)
	defer conn.Close()
	if response.StatusCode != 200 || <-targets != "web.example:443" {
		t.Fatalf("bound: status %d", response.StatusCode)
	}
	expectOpen(t, "bound, unchanged", conn, br)
	source.set(Plan{Mode: "wait", Offline: "wait", Excluded: []string{"other.example"}})
	// Two ticks: the second is taken only once the first refresh was applied. Nothing taking them means no refresh.
	for i := 0; i < 2; i++ {
		select {
		case ticks <- time.Time{}:
		case <-time.After(3 * time.Second):
			t.Fatal("the bound warm bridge does not refresh its plan")
		}
	}
	select {
	case got := <-asked:
		if got != "desk-s0123456789abcdef" {
			t.Fatalf("refresh asked for %q, not the bound desk", got)
		}
	default:
		t.Fatal("the bound warm bridge did not re-read its desk's plan")
	}
	expectClosed(t, "route removed", conn, br)
	expectRefused(t, "route removed", address, "web.example:443")
	if direct.Load() {
		t.Fatal("a warm bridge dialed a site directly")
	}
}

// mainNetwork is Network main's desk read and exit check (server/link/egress.js before Network#1572): every desk read
// issues a new main credential and replaces the stored one, and the exit's open accepts only the newest.
type mainNetwork struct {
	reads   atomic.Int32
	current atomic.Pointer[string]
	relay   string
	targets chan string
}

func newMainNetwork(t *testing.T) *mainNetwork {
	t.Helper()
	m := &mainNetwork{targets: make(chan string, 8)}
	none := ""
	m.current.Store(&none)
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["session_id"] != "s" || b["credential"] == "" || b["credential"] != *m.current.Load() {
			w.WriteHeader(403)
			return
		}
		_ = json.NewEncoder(w).Encode(Grant{Session: "s", Node: "n", Enabled: true, Cap: 100000, Expires: time.Now().Add(time.Minute).UnixMilli()})
	}))
	t.Cleanup(network.Close)
	budget, _ := NewBudget(filepath.Join(t.TempDir(), "usage"))
	endpoint := httptest.NewServer(&Endpoint{Client: &Client{Base: network.URL}, Link: "n", Budget: budget, Pause: func() bool { return false }, Dial: func(ctx context.Context, s string) (net.Conn, error) {
		select {
		case m.targets <- s:
		default:
		}
		return echoDial(ctx, s)
	}})
	t.Cleanup(endpoint.Close)
	m.relay = "ws" + strings.TrimPrefix(endpoint.URL, "http") + "/__ov_egress"
	return m
}

// desk is one GET of the desk's plan: a new credential, as Network main issues on every read.
func (m *mainNetwork) desk() (Plan, error) {
	n := m.reads.Add(1)
	credential := fmt.Sprintf("%043d", n)
	m.current.Store(&credential)
	return Plan{Mode: "link", Relay: m.relay, Session: "s", Credential: credential, Offline: "wait"}, nil
}

// sendTicks hands the refresh loop two ticks; the second is taken only once the first was handled.
func sendTicks(t *testing.T, ticks chan<- time.Time) {
	t.Helper()
	for i := 0; i < 2; i++ {
		select {
		case ticks <- time.Time{}:
		case <-time.After(3 * time.Second):
			t.Fatal("the bridge's refresh loop does not take its ticks")
		}
	}
}

// Review 12-22 (1): against Network main, which issues a new credential on every desk read, a running desk that
// holds a link credential does not re-read its plan, so the open tunnel through the computer and the exit's own
// re-check keep the credential they started with. A plan with no link path (nothing a new credential could cut) is
// still followed, so a desk that started direct picks up its computer once it is online.
func TestBridgeKeepsLinkCredentialAgainstRotatingNetwork(t *testing.T) {
	for _, tc := range []struct {
		name         string
		startsDirect bool
	}{
		{"desk started on its computer", false},
		{"desk started direct, computer came online", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMainNetwork(t)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			ticks := make(chan time.Time)
			var direct atomic.Int32
			initial := Plan{Mode: "direct", Offline: "wait"}
			if !tc.startsDirect {
				initial, _ = m.desk() // the launch read, as desk_sandbox makes it
			}
			server := bridgeWithTicks(ctx, listener, initial, m.desk, ticks, func(ctx context.Context, s string) (net.Conn, error) {
				direct.Add(1)
				return echoDial(ctx, s)
			})
			t.Cleanup(func() { _ = server.Close(); cancel() })
			address := listener.Addr().String()
			if tc.startsDirect {
				sendTicks(t, ticks) // the computer is online now: the first read gives the link plan
			}
			conn, br, response := proxyConnect(t, address)
			defer conn.Close()
			if response.StatusCode != 200 || <-m.targets != "web.example:443" {
				t.Fatalf("tunnel through the computer refused: %d", response.StatusCode)
			}
			expectOpen(t, "before", conn, br)
			sendTicks(t, ticks)
			sendTicks(t, ticks)
			if got := m.reads.Load(); got != 1 {
				t.Fatalf("the desk re-read its plan %d times while it held a link credential; Network main replaced it each time", got-1)
			}
			expectOpen(t, "after the refresh ticks", conn, br)
			again, _, response2 := proxyConnect(t, address)
			again.Close()
			if response2.StatusCode != 200 {
				t.Fatalf("a new request after the refresh ticks failed: %d", response2.StatusCode)
			}
			if direct.Load() != 0 {
				t.Fatal("a site was dialed directly")
			}
		})
	}
}

// Review 12-22 (2): Network main returns the stored rules unresolved, so a site routed through "home" reaches the exit
// as via "home". On the desk's main session (main switch on) and on a route session alike it loads through this
// computer, as Network's own open() treats it; "none" and another machine's id are still refused.
func TestExitServesUnresolvedHomeRule(t *testing.T) {
	credential := strings.Repeat("c", 43)
	home := []SiteRoute{{Site: "web.example", Via: "home"}}
	for _, tc := range []struct {
		name    string
		grant   Grant
		allowed bool
	}{
		{"main switch on", Grant{Session: "s", Node: "n", Enabled: true, SiteRoutes: home}, true},
		{"route session, main switch off", Grant{Session: "s", Node: "n", Enabled: false, SiteRoutes: home}, true},
		{"home resolved to none", Grant{Session: "s", Node: "n", Enabled: true, SiteRoutes: []SiteRoute{{Site: "web.example", Via: "none"}}}, false},
		{"another machine's rule", Grant{Session: "s", Node: "n", Enabled: true, SiteRoutes: []SiteRoute{{Site: "web.example", Via: "lnk_other"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant := tc.grant
			grant.Cap, grant.Expires = 100000, time.Now().Add(time.Minute).UnixMilli()
			relay, targets := fakeScopeRelay(t, grant)
			address, closeBridge := bridgeListener(t, Plan{Mode: "link", Relay: relay, Session: "s", Credential: credential, Offline: "wait"}, nil)
			defer closeBridge()
			conn, br, response := proxyConnect(t, address)
			defer conn.Close()
			if (response.StatusCode == 200) != tc.allowed {
				t.Fatalf("status %d, allowed %v", response.StatusCode, tc.allowed)
			}
			if tc.allowed {
				if got := <-targets; got != "web.example:443" {
					t.Fatalf("dialed %q", got)
				}
				expectOpen(t, tc.name, conn, br)
			} else if len(targets) != 0 {
				t.Fatal("a refused site was dialed at the exit")
			}
		})
	}
}

// Review 12-22 (1): the desk plan's stable_credentials word is read from Network's reply, and is off when absent (every
// reply Network main sends today), so such a plan holding a link path is not re-read.
func TestDeskReadsStableCredentials(t *testing.T) {
	for _, tc := range []struct {
		reply      string
		stable     bool
		rereadable bool
	}{
		{`{"mode":"direct","offline_choice":"wait","routes":[{"site":"web.example","mode":"link","relay_url":"wss://r.openvibe.link/__ov_egress","session_id":"r","credential":"` + strings.Repeat("r", 43) + `"}]}`, false, false},
		{`{"mode":"direct","offline_choice":"wait","stable_credentials":true,"routes":[{"site":"web.example","mode":"link","relay_url":"wss://r.openvibe.link/__ov_egress","session_id":"r","credential":"` + strings.Repeat("r", 43) + `"}]}`, true, true},
		{`{"mode":"direct","offline_choice":"wait"}`, false, true},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, tc.reply) }))
		p, err := (&Client{Base: server.URL, Tokens: fakeTokens{}}).Desk(context.Background(), "desk-1")
		server.Close()
		if err != nil || p.StableCredentials != tc.stable || rereadable(p) != tc.rereadable {
			t.Fatalf("%s: err %v, stable %v, rereadable %v", tc.reply, err, p.StableCredentials, rereadable(p))
		}
	}
}
