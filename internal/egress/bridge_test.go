package egress

import (
	"bufio"
	"context"
	"errors"
	"encoding/json"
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

func TestBridgeRefreshOverridesRunningPlan(t *testing.T) {
	credential := strings.Repeat("r", 43)
	relay, targets := fakeRelay(t, "route-session", credential)
	var direct atomic.Bool
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	initial := Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "link", Relay: relay, Session: "route-session", Credential: credential}}}
	// The route was removed after launch: the refreshed plan is plain direct, and the running
	// desk must follow it instead of retaining the removed route.
	server := BridgeWithRefresh(ctx, listener, initial, func() (Plan, error) { return Plan{Mode: "direct", Offline: "wait"}, nil }, func(ctx context.Context, s string) (net.Conn, error) { direct.Store(true); return echoDial(ctx, s) })
	defer server.Close()
	conn, _, response := proxyConnect(t, listener.Addr().String())
	defer conn.Close()
	if response.StatusCode != 200 || !direct.Load() {
		t.Fatalf("refreshed plan not applied: status %d direct %v", response.StatusCode, direct.Load())
	}
	select {
	case got := <-targets:
		t.Fatalf("removed route still reached the relay for %s", got)
	default:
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
	base := Grant{Session: "s", Node: "n", Enabled: false, Cap: 100000, Expires: time.Now().Add(time.Minute).UnixMilli(), SiteRoutes: []SiteRoute{{Site: "web.example", Via: "home"}}}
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
		{"global on, openvibe winner refused", Grant{Enabled: true, SiteRoutes: []SiteRoute{{Site: "web.example", Via: "openvibe"}}}, "web.example:443", false},
		{"global on, home winner allowed", Grant{Enabled: true, SiteRoutes: []SiteRoute{{Site: "web.example", Via: "home"}}}, "web.example:443", true},
		{"global on, this-machine winner allowed", Grant{Enabled: true, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n1"}}}, "sub.web.example:443", true},
		{"global on, other-machine winner refused", Grant{Enabled: true, Node: "n1", SiteRoutes: []SiteRoute{{Site: "web.example", Via: "n2"}}}, "web.example:443", false},
		{"more-specific openvibe beats parent home", Grant{Enabled: true, SiteRoutes: []SiteRoute{{Site: "example", Via: "home"}, {Site: "web.example", Via: "openvibe"}}}, "web.example:443", false},
		{"excluded beats home winner", Grant{Enabled: true, Excluded: []string{"web.example"}, SiteRoutes: []SiteRoute{{Site: "web.example", Via: "home"}}}, "web.example:443", false},
		{"global off, rule removed", Grant{Enabled: false}, "web.example:443", false},
		{"global off, home winner kept", Grant{Enabled: false, SiteRoutes: []SiteRoute{{Site: "web.example", Via: "home"}}}, "web.example:443", true},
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

// Link#257 FIX 3: a desk refusal strips direct coverage from the held plan.
func TestBridgeRefreshErrorStripsDirectRoutes(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var direct atomic.Bool
	initial := Plan{Mode: "direct", Offline: "wait", Routes: []Route{{Site: "web.example", Mode: "link", Session: "s", Credential: strings.Repeat("r", 43), Relay: "wss://127.0.0.1/__ov_egress"}}}
	server := BridgeWithRefresh(ctx, listener, initial, func() (Plan, error) { return Plan{}, errors.New("desk refused") }, func(ctx context.Context, s string) (net.Conn, error) { direct.Store(true); return echoDial(ctx, s) })
	defer server.Close()
	conn, _, response := proxyConnect(t, listener.Addr().String())
	defer conn.Close()
	if direct.Load() {
		t.Fatal("direct dial ran after a desk refusal stripped direct coverage")
	}
	if response.StatusCode == 200 {
		t.Fatalf("refused desk still served the host: %d", response.StatusCode)
	}
}

// Link#257 FIX 3: adopting a plan that stops covering a host closes its open
// direct tunnel; hosts still covered keep theirs.
func TestPlanAdoptionClosesStaleDirectTunnels(t *testing.T) {
	holder := &planHolder{plan: Plan{Mode: "direct"}}
	serverEnd, clientEnd := net.Pipe()
	defer clientEnd.Close()
	holder.trackDirect(serverEnd, "web.example")
	holder.adopt(Plan{Mode: "wait"})
	done := make(chan error, 1)
	go func() { buf := make([]byte, 1); _, err := clientEnd.Read(buf); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stale direct tunnel still readable after adoption")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stale direct tunnel was not closed by adoption")
	}
	holder2 := &planHolder{plan: Plan{Mode: "direct"}}
	s2, c2 := net.Pipe()
	defer c2.Close()
	holder2.trackDirect(s2, "web.example")
	holder2.adopt(Plan{Mode: "direct"})
	if _, ok := holder2.direct[s2]; !ok {
		t.Fatal("still-covered direct tunnel was closed")
	}
	holder2.untrackDirect(s2)
}

// Network#1572: adopting a plan whose rules changed or were removed reapplies
// to existing link tunnels: a tunnel survives only while the new plan still
// routes its host over the exact session/credential it was dialed with.
func TestPlanAdoptionReappliesLinkTunnels(t *testing.T) {
	cred := strings.Repeat("c", 43)
	routePlan := Plan{Mode: "direct", Routes: []Route{{Site: "web.example", Mode: "link", Relay: "ws://relay", Session: "route-session", Credential: cred}}}
	cases := []struct {
		name string
		plan Plan
		keep bool
	}{
		{"rule unchanged", routePlan, true},
		{"rule removed, main direct", Plan{Mode: "direct"}, false},
		{"rule changed to direct", Plan{Mode: "direct", Routes: []Route{{Site: "web.example", Mode: "direct"}}}, false},
		{"rule changed credential", Plan{Mode: "direct", Routes: []Route{{Site: "web.example", Mode: "link", Relay: "ws://relay", Session: "route-session", Credential: strings.Repeat("d", 43)}}}, false},
		{"rule changed to other session", Plan{Mode: "direct", Routes: []Route{{Site: "web.example", Mode: "link", Relay: "ws://relay", Session: "other-session", Credential: cred}}}, false},
		{"site excluded now", Plan{Mode: "direct", Excluded: []string{"web.example"}, Routes: routePlan.Routes}, false},
		{"rule removed, main link is the dialed session", Plan{Mode: "link", Session: "route-session", Credential: cred}, true},
	}
	for _, tc := range cases {
		holder := &planHolder{plan: routePlan}
		serverEnd, clientEnd := net.Pipe()
		holder.trackLink(serverEnd, "web.example", "route-session", cred)
		holder.adopt(tc.plan)
		if tc.keep {
			if _, ok := holder.link[serverEnd]; !ok {
				t.Fatalf("%s: tunnel closed though still routed the same way", tc.name)
			}
			holder.untrackLink(serverEnd)
			_ = serverEnd.Close()
		} else {
			if _, ok := holder.link[serverEnd]; ok {
				t.Fatalf("%s: tunnel kept though the rule changed/removed", tc.name)
			}
		}
		_ = clientEnd.Close()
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
