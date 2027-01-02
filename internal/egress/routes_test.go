package egress

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const (
	routeSession = "ses_01JROUTE0000000000000000000"
	routeNode    = "lnk_route_node"
	routeName_   = "relay.example"
)

var routeCredential = strings.Repeat("r", 43)

// routeExit is one machine's exit with a fake Network whose recheck answer the test sets (nil: 403, as for a revoked
// node or a switch turned off on My machines). It returns the relay URL, the dials made and what Network was asked.
type routeExit struct {
	url    string
	routes *Routes
	budget *Budget
	act    *Activity
	answer atomic.Pointer[map[string]any]
	asked  atomic.Int64
	last   atomic.Pointer[map[string]string]
	dials  chan string
}

func newRouteExit(t *testing.T, on bool, cap int64) *routeExit {
	t.Helper()
	x := &routeExit{routes: NewRoutes(on), act: &Activity{}, dials: make(chan string, 8)}
	x.routes.heard(heartbeatAnswer{Cap: &cap})
	x.setAnswer(map[string]any{"host": "chat.example", "port": 8443})
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		x.asked.Add(1)
		x.last.Store(&b)
		a := x.answer.Load()
		if a == nil || b["session_id"] != routeSession || b["credential"] != routeCredential || b["route"] != routeName_ {
			w.WriteHeader(403)
			return
		}
		_ = json.NewEncoder(w).Encode(*a)
	}))
	t.Cleanup(network.Close)
	x.budget, _ = NewBudget(filepath.Join(t.TempDir(), "usage.json"))
	endpoint := httptest.NewServer(&Endpoint{Client: &Client{Base: network.URL}, Link: routeNode, Budget: x.budget, Pause: func() bool { return false },
		Activity: x.act, Routes: x.routes, Every: 50 * time.Millisecond,
		Dial: func(context.Context, string) (net.Conn, error) {
			t.Error("a route connection used the browsing dial")
			return nil, io.EOF
		},
		RouteDial: func(ctx context.Context, address string) (net.Conn, error) {
			x.dials <- address
			return echoDial(ctx, address)
		}})
	t.Cleanup(endpoint.Close)
	x.url = "ws" + strings.TrimPrefix(endpoint.URL, "http") + "/__ov_egress"
	return x
}

// setAnswer is Network's recheck reply (server/link/routing.js recheck): one host, one port.
func (x *routeExit) setAnswer(a map[string]any) {
	if a == nil {
		x.answer.Store(nil)
		return
	}
	reply := map[string]any{"session_id": routeSession, "node_id": routeNode, "expires_at": time.Now().Add(5 * time.Minute).UnixMilli(),
		"route": routeName_, "allow": []map[string]any{{"host": a["host"], "ports": []any{a["port"]}}}}
	for k, v := range a {
		if k != "host" && k != "port" {
			reply[k] = v
		}
	}
	x.answer.Store(&reply)
}

// connect opens the relay with a route credential and asks for target; it answers the status and the open tunnel.
func (x *routeExit) connect(t *testing.T, route, target string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	h := http.Header{"X-OV-Session": {routeSession}, "X-OV-Egress": {routeCredential}}
	if route != "" {
		h.Set("X-OV-Route", route)
	}
	ws, resp, err := websocket.DefaultDialer.Dial(x.url, h)
	if err != nil {
		if resp == nil {
			t.Fatal(err)
		}
		return resp.StatusCode, nil, nil
	}
	c := &wsConn{Conn: ws}
	t.Cleanup(func() { c.Close() })
	auth := base64.StdEncoding.EncodeToString([]byte(routeSession + ":" + routeCredential))
	_, _ = io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\nProxy-Authorization: Basic "+auth+"\r\n\r\n")
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	br := bufio.NewReader(c)
	r, err := http.ReadResponse(br, nil)
	if err != nil {
		return 0, nil, nil
	}
	return r.StatusCode, c, br
}

func (x *routeExit) noDial(t *testing.T, what string) {
	t.Helper()
	select {
	case d := <-x.dials:
		t.Fatalf("%s: dialed %s", what, d)
	default:
	}
}

// The plan's test: a port not on the list is refused at the device, before any connection is made. So is another host,
// and an address written in place of the host name. Only the exact host and port Network answered is dialed.
func TestRoutePortNotOnTheListIsRefusedAtTheDevice(t *testing.T) {
	x := newRouteExit(t, true, 1<<20)
	for _, target := range []string{"chat.example:443", "chat.example:8444", "other.example:8443", "video.chat.example:8443", "93.184.216.34:8443"} {
		if status, _, _ := x.connect(t, routeName_, target); status != 403 {
			t.Fatalf("%s: got %d, want 403", target, status)
		}
		x.noDial(t, target)
	}
	if b := *x.last.Load(); b["route"] != routeName_ || b["link_id"] != routeNode {
		t.Fatalf("the recheck did not name the route and this machine: %v", b)
	}
	status, c, br := x.connect(t, routeName_, "CHAT.example.:8443")
	if status != 200 {
		t.Fatalf("the route's own host and port: %d", status)
	}
	if d := <-x.dials; d != "CHAT.example.:8443" {
		t.Fatalf("dialed %s", d)
	}
	_, _ = c.Write([]byte("hi"))
	got := make([]byte, 2)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "hi" {
		t.Fatalf("bytes lost: %v", err)
	}
	if u := x.budget.RouteUsage(); u != 4 {
		t.Fatalf("route bytes this month: %d, want 4", u)
	}
}

// Each refusal before a connection: this machine's switch off (Network is not even asked), a malformed route name,
// no heartbeat answer yet, a recheck that is not exactly one host name and one port, and a desk session where routes
// only are carried.
func TestRouteRefusals(t *testing.T) {
	off := newRouteExit(t, false, 1<<20)
	if status, _, _ := off.connect(t, routeName_, "chat.example:8443"); status != 403 || off.asked.Load() != 0 {
		t.Fatalf("switch off: %d, Network asked %d times", status, off.asked.Load())
	}
	x := newRouteExit(t, true, 1<<20)
	if status, _, _ := x.connect(t, "Relay Example", "chat.example:8443"); status != 403 || x.asked.Load() != 0 {
		t.Fatalf("a malformed route name: %d", status)
	}
	for name, answer := range map[string]map[string]any{
		"another route":      {"host": "chat.example", "port": 8443, "route": "relay.other"},
		"an address":         {"host": "93.184.216.34", "port": 8443},
		"a pattern":          {"host": "*.chat.example", "port": 8443},
		"no port":            {"host": "chat.example", "port": 0},
		"another machine":    {"host": "chat.example", "port": 8443, "node_id": "lnk_other"},
		"expired":            {"host": "chat.example", "port": 8443, "expires_at": time.Now().Add(-time.Second).UnixMilli()},
		"a desk's site list": {"host": "chat.example", "port": 8443, "route": ""},
	} {
		x.setAnswer(answer)
		if status, _, _ := x.connect(t, routeName_, "chat.example:8443"); status != 403 {
			t.Fatalf("%s: got %d", name, status)
		}
	}
	x.setAnswer(map[string]any{"host": "chat.example", "port": 8443})
	two := *x.answer.Load()
	two["allow"] = []map[string]any{{"host": "chat.example", "ports": []int{8443, 443}}}
	x.answer.Store(&two)
	if status, _, _ := x.connect(t, routeName_, "chat.example:8443"); status != 403 {
		t.Fatalf("two ports: got %d", status)
	}
	x.noDial(t, "refused rechecks")

	unheard := newRouteExit(t, true, 1<<20)
	unheard.routes.heard(heartbeatAnswer{})
	if status, _, _ := unheard.connect(t, routeName_, "chat.example:8443"); status != 403 {
		t.Fatalf("no heartbeat answer: got %d", status)
	}
	if s := unheard.act.Status(); s.LastRefused != RefusedNotConfirmed {
		t.Fatalf("refusal reason: %q", s.LastRefused)
	}

	only := newRouteExit(t, true, 1<<20)
	only.routes.heard(heartbeatAnswer{RoutesOnly: true})
	before := only.asked.Load()
	if status, _, _ := only.connect(t, "", "chat.example:443"); status != 403 || only.asked.Load() != before {
		t.Fatalf("a desk session on a routes-only machine: %d", status)
	}
	if s := only.act.Status(); s.LastRefused != RefusedRoutesOnly {
		t.Fatalf("refusal reason: %q", s.LastRefused)
	}
}

// The month's allowance: used up before, nothing opens; used up during, the connection ends.
func TestRouteAllowance(t *testing.T) {
	x := newRouteExit(t, true, 10)
	_ = x.budget.Reserve(10, 10)
	if status, _, _ := x.connect(t, routeName_, "chat.example:8443"); status != 403 {
		t.Fatalf("allowance used: got %d", status)
	}
	y := newRouteExit(t, true, 8)
	status, c, br := y.connect(t, routeName_, "chat.example:8443")
	if status != 200 {
		t.Fatalf("got %d", status)
	}
	_, _ = c.Write([]byte("0123456789"))
	if n, _ := io.ReadFull(br, make([]byte, 10)); n == 10 {
		t.Fatal("more than the allowance went through")
	}
	if u := y.budget.RouteUsage(); u > 8 {
		t.Fatalf("route bytes %d over the allowance", u)
	}
}

// Open connections end within seconds when this machine's switch goes off, when Network stops confirming (a revoked
// node, My machines' switch off, a paused route) and when Network answers that the owner's allowance is now 0.
func TestRouteOpenConnectionsEnd(t *testing.T) {
	for name, stop := range map[string]func(*routeExit){
		"switch off here":   func(x *routeExit) { x.routes.SetOn(false) },
		"revoked node":      func(x *routeExit) { x.setAnswer(nil) },
		"allowance to zero": func(x *routeExit) { zero := int64(0); x.routes.heard(heartbeatAnswer{Cap: &zero}) },
		"another port now":  func(x *routeExit) { x.setAnswer(map[string]any{"host": "chat.example", "port": 9000}) },
	} {
		x := newRouteExit(t, true, 1<<20)
		status, c, br := x.connect(t, routeName_, "chat.example:8443")
		if status != 200 {
			t.Fatalf("%s: got %d", name, status)
		}
		if s := x.routes.status(x.budget); s == nil || s.Open != 1 || !s.On {
			t.Fatalf("%s: status %+v", name, s)
		}
		stop(x)
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := br.ReadByte(); err == nil || strings.Contains(err.Error(), "timeout") {
			t.Fatalf("%s: the open connection did not end: %v", name, err)
		}
	}
}

// A name is looked up once: the address checked is the address connected to, whether the next look would say
// something else or not. Private, local and metadata addresses are refused after the lookup, whatever port a route names.
func TestRouteDialPinsTheAddressItChecked(t *testing.T) {
	looks := 0
	answers := []string{"93.184.216.34", "127.0.0.1"}
	resolve := func(context.Context, string) ([]net.IPAddr, error) {
		ip := answers[looks%2]
		looks++
		return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
	}
	var dialed string
	dial := func(_ context.Context, _, a string) (net.Conn, error) { dialed = a; return nil, nil }
	if _, err := pinnedDial(context.Background(), "chat.example:8443", false, resolve, dial); err != nil || dialed != "93.184.216.34:8443" || looks != 1 {
		t.Fatalf("dialed %q after %d looks: %v", dialed, looks, err)
	}
	answers = []string{"10.0.0.7", "93.184.216.34"}
	looks, dialed = 0, ""
	if _, err := pinnedDial(context.Background(), "chat.example:8443", false, resolve, dial); err == nil || dialed != "" || looks != 1 {
		t.Fatalf("a private first answer was dialed (%q) or looked up again (%d)", dialed, looks)
	}
	for _, ip := range []string{"169.254.169.254", "::1", "100.64.0.1", "fd00::1", "192.168.1.1"} {
		answers, looks, dialed = []string{ip, ip}, 0, ""
		if _, err := pinnedDial(context.Background(), "chat.example:8443", false, resolve, dial); err == nil || dialed != "" {
			t.Fatalf("%s was dialed", ip)
		}
	}
	answers, looks = []string{"93.184.216.34", "93.184.216.34"}, 0
	if _, err := pinnedDial(context.Background(), "chat.example:8443", true, resolve, dial); err == nil {
		t.Fatal("browsing reached a port other than 80 and 443")
	}
}

// OpenVibe's own nodes heartbeat as routes_only; a person's heartbeat gives the month's allowance; a failed one
// leaves no allowance, so nothing new opens.
func TestHeartbeatSetsRoutesOnlyAndAllowance(t *testing.T) {
	var reply atomic.Value
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reply.Load().(string) == "" {
			w.WriteHeader(403)
			return
		}
		_, _ = io.WriteString(w, reply.Load().(string))
	}))
	defer network.Close()
	client := &Client{Base: network.URL, Tokens: fakeTokens{}}
	routes := NewRoutes(true)
	relay := &relayState{routes: routes}
	relay.connected()
	for _, tc := range []struct {
		reply string
		only  bool
		cap   int64
	}{
		{`{"routes_only":true}`, true, math.MaxInt64},
		{`{"egress_via_link":true,"monthly_bytes":5000}`, false, 5000},
		{``, false, -1},
		{`{"egress_via_link":true}`, false, -1},
	} {
		reply.Store(tc.reply)
		relay.heartbeat(context.Background(), client, "wss://x.openvibe.link/__ov_egress")
		if routes.Only() != tc.only || routes.allowance() != tc.cap {
			t.Fatalf("%q: only %v, allowance %d", tc.reply, routes.Only(), routes.allowance())
		}
	}
}
