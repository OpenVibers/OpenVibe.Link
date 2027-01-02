package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// The WebSocket is the byte pipe already supported by Connect; no destination or credential is in its URL.
type wsConn struct {
	*websocket.Conn
	reader io.Reader
	mu     sync.Mutex
}

func (c *wsConn) Read(b []byte) (int, error) {
	for {
		if c.reader == nil {
			kind, r, err := c.NextReader()
			if err != nil {
				return 0, err
			}
			if kind != websocket.BinaryMessage {
				return 0, errors.New("binary stream required")
			}
			c.reader = r
		}
		n, err := c.reader.Read(b)
		if err == io.EOF {
			c.reader = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}
func (c *wsConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.WriteMessage(websocket.BinaryMessage, b); err != nil {
		return 0, err
	}
	return len(b), nil
}
func (c *wsConn) LocalAddr() net.Addr  { return c.UnderlyingConn().LocalAddr() }
func (c *wsConn) RemoteAddr() net.Addr { return c.UnderlyingConn().RemoteAddr() }
func (c *wsConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}

type Endpoint struct {
	Client *Client
	Link   string
	Budget *Budget
	Dial   DialFunc
	Pause  func() bool
	// Activity (may be nil) counts what this exit carried and refused, for `openvibe-link status`.
	Activity *Activity
	// Routes (nil: none) carries route credentials (X-OV-Route), dialed with RouteDial (RouteDial field: tests).
	Routes    *Routes
	RouteDial DialFunc
	// Every is how often an open connection is checked again with Network (default 5 s).
	Every time.Duration
}

// open asks Network about a session: a route credential names its route and is carried only while this machine's
// switch is on and Network has told it the month's allowance; a desk session is refused where routes only are carried.
func (e *Endpoint) open(ctx context.Context, session, credential, route string) (Grant, string, error) {
	if route == "" {
		if e.Routes.Only() {
			return Grant{}, RefusedRoutesOnly, errors.New("this machine carries routes only")
		}
		g, err := e.Client.Open(ctx, session, credential, e.Link)
		return g, RefusedNotConfirmed, err
	}
	if !routeName.MatchString(route) || len(route) > 64 || !e.Routes.On() {
		return Grant{}, RefusedRoutesOff, errRoutesOff
	}
	g, err := e.Client.OpenRoute(ctx, session, credential, e.Link, route)
	if g.Cap = e.Routes.allowance(); err == nil && g.Cap < 0 {
		err = errors.New("OpenVibe's network has not answered this machine's heartbeat")
	}
	return g, RefusedNotConfirmed, err
}

func (e *Endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/__ov_egress" || r.Method != "GET" {
		http.Error(w, "refused", 403)
		return
	}
	session, credential, route := r.Header.Get("X-OV-Session"), r.Header.Get("X-OV-Egress"), r.Header.Get("X-OV-Route")
	grant, why, err := e.open(r.Context(), session, credential, route)
	// Why a browsing session was refused, in the log (12-13: QA's sessions failed with ERR_TUNNEL_CONNECTION_FAILED twice
	// and nothing on either machine said why). The session id only; never the credential.
	if err != nil {
		slog.Warn("browsing through this computer refused: "+why, "session", session, "err", err)
		e.Activity.Refused(why)
		http.Error(w, "refused", 403)
		return
	}
	if e.Pause() {
		slog.Warn("browsing through this computer refused: paused (on battery or a metered connection)", "session", session)
		e.Activity.Refused(RefusedPaused)
		http.Error(w, "refused", 403)
		return
	}
	if e.Budget.Reserve(0, grant.Cap) != nil {
		slog.Warn("browsing through this computer refused: the month's limit is used", "session", session)
		e.Activity.Refused(RefusedLimit)
		http.Error(w, "refused", 403)
		return
	}
	ws, err := (&websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(64 << 10)
	conn := &wsConn{Conn: ws}
	defer conn.Close()
	if route != "" {
		e.Routes.opened(1)
		defer e.Routes.opened(-1)
	}
	// A route credential reaches its one host and port only; a desk session its site scope.
	scope := func(g Grant, address string) bool {
		if route != "" {
			return routeAllowed(g, address)
		}
		return exitAllowed(g, e.Link, address)
	}
	every := e.Every
	if every <= 0 {
		every = 5 * time.Second
	}
	ctx, cancel := context.WithCancel(r.Context())
	var currentCap atomic.Int64
	currentCap.Store(grant.Cap)
	// The scope consulted by dial is the CURRENT grant: each successful re-open
	// replaces it whole, so edits, removals and reassignments apply to new dials
	// on this already-open session (Link#257 FIX 2).
	var current atomic.Value
	current.Store(grant)
	// A grant opened as a per-site route session (main switch off in its first reply) stays one:
	// a later reply can narrow its scope but never widen it to the main switch's, whatever the
	// rules change to. (Network main sends the main switch's value on route sessions too, so
	// there a route session opened with the switch on is not told apart from the main one.)
	mainGrant := grant.Enabled
	// The address this connection dialed, so a grant change that stops
	// covering it closes the existing stream too (Network#1572), not only
	// future dials.
	var dialed atomic.Value
	defer cancel()
	// Revocation, a stop, opt-out and a newly reported battery state close existing streams too.
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				g, _, err := e.open(ctx, session, credential, route)
				if err == nil {
					g.Enabled = g.Enabled && mainGrant
					current.Store(g)
					if addr, ok := dialed.Load().(string); ok && addr != "" && !scope(g, addr) {
						cancel()
						_ = conn.Close()
						return
					}
				}
				currentCap.Store(g.Cap)
				if err != nil || e.Pause() || e.Budget.Reserve(0, g.Cap) != nil {
					cancel()
					_ = conn.Close()
					return
				}
			}
		}
	}()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(conn)
	first, err := br.Peek(1)
	if err != nil {
		return
	}
	dial := e.Dial
	if route != "" {
		dial = e.RouteDial
		if dial == nil {
			dial = RouteDial
		}
	}
	if dial == nil {
		dial = PublicDial
	}
	// The exit enforces the current site scope itself, so a stale or bypassing desk cannot send an
	// excluded site through this computer, and a per-site route session (main switch off) can only
	// reach the sites its rule still covers. Network re-checks the same rules on every re-open.
	baseDial := dial
	dial = func(ctx context.Context, address string) (net.Conn, error) {
		if !scope(current.Load().(Grant), address) {
			return nil, errors.New("site outside this session's scope")
		}
		c, err := baseDial(ctx, address)
		if err == nil {
			dialed.Store(address)
		}
		return c, err
	}
	var upstream net.Conn
	if first[0] == 5 {
		upstream, err = e.socks(ctx, conn, br, session, credential, dial)
	} else {
		upstream, br, err = e.http(ctx, conn, br, session, credential, dial, grant.Cap, route != "")
	}
	if err != nil {
		return
	}
	defer upstream.Close()
	go func() { <-ctx.Done(); _ = upstream.Close() }()
	_ = conn.SetReadDeadline(time.Time{})
	copyBudget := func(dst net.Conn, src io.Reader, answered func()) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				if e.Budget.reserve(int64(n), currentCap.Load(), route != "") != nil {
					return
				}
				if answered != nil {
					// The site answered through this computer: count it before its bytes go back, so the desk can
					// never have the page while `status` does not count it yet.
					answered()
					answered = nil
				}
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	done := make(chan struct{}, 1)
	go func() { copyBudget(upstream, br, nil); _ = upstream.Close(); _ = conn.Close(); done <- struct{}{} }()
	copyBudget(conn, upstream, e.Activity.Carried)
	_ = conn.Close()
	_ = upstream.Close()
	<-done
}
func (e *Endpoint) http(ctx context.Context, c net.Conn, br *bufio.Reader, session, credential string, dial DialFunc, cap int64, route bool) (net.Conn, *bufio.Reader, error) {
	r, next, err := readRequest(br)
	br = next
	if err != nil {
		return nil, br, err
	}
	expected := "Basic " + base64.StdEncoding.EncodeToString([]byte(session+":"+credential))
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Proxy-Authorization")), []byte(expected)) != 1 {
		_, _ = io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\nConnection: close\r\n\r\n")
		return nil, br, errors.New("refused")
	}
	address := r.Host
	if r.Method != "CONNECT" {
		if r.URL.Scheme != "http" || r.URL.User != nil {
			return nil, br, errors.New("HTTP proxy required")
		}
		address = r.URL.Host
		if r.URL.Port() == "" {
			address = net.JoinHostPort(r.URL.Hostname(), "80")
		}
	}
	upstream, err := dial(ctx, address)
	if err != nil {
		e.Activity.Refused(RefusedSite)
		_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
		return nil, br, err
	}
	if r.Method == "CONNECT" {
		_, err = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
	} else {
		r.Header.Del("Proxy-Authorization")
		r.Header.Del("Proxy-Connection")
		r.Close = true
		// Count request headers and bodies as well as the response. Reserve in the writer before any bytes leave.
		err = r.Write(&budgetWriter{Writer: upstream, budget: e.Budget, cap: cap, route: route})
	}
	if err != nil {
		_ = upstream.Close()
		return nil, br, err
	}
	return upstream, br, nil
}

type budgetWriter struct {
	io.Writer
	budget *Budget
	cap    int64
	route  bool
}

func (w *budgetWriter) Write(b []byte) (int, error) {
	if err := w.budget.reserve(int64(len(b)), w.cap, w.route); err != nil {
		return 0, err
	}
	return w.Writer.Write(b)
}
func (e *Endpoint) socks(ctx context.Context, c net.Conn, br *bufio.Reader, session, credential string, dial DialFunc) (net.Conn, error) {
	head := make([]byte, 2)
	if _, err := io.ReadFull(br, head); err != nil {
		return nil, err
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(br, methods); err != nil {
		return nil, err
	}
	found := false
	for _, m := range methods {
		if m == 2 {
			found = true
		}
	}
	if !found {
		_, _ = c.Write([]byte{5, 255})
		return nil, errors.New("authentication required")
	}
	_, _ = c.Write([]byte{5, 2})
	if _, err := io.ReadFull(br, head); err != nil || head[0] != 1 {
		return nil, errors.New("authentication required")
	}
	user := make([]byte, int(head[1]))
	if _, err := io.ReadFull(br, user); err != nil {
		return nil, err
	}
	n, err := br.ReadByte()
	if err != nil {
		return nil, err
	}
	pass := make([]byte, int(n))
	if _, err = io.ReadFull(br, pass); err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(user, []byte(session)) != 1 || subtle.ConstantTimeCompare(pass, []byte(credential)) != 1 {
		_, _ = c.Write([]byte{1, 1})
		return nil, errors.New("refused")
	}
	_, _ = c.Write([]byte{1, 0})
	req := make([]byte, 4)
	if _, err = io.ReadFull(br, req); err != nil {
		return nil, err
	}
	if req[0] != 5 || req[1] != 1 || req[2] != 0 {
		_, _ = c.Write([]byte{5, 7, 0, 1, 0, 0, 0, 0, 0, 0})
		return nil, errors.New("CONNECT only")
	}
	var host string
	switch req[3] {
	case 3:
		n, err = br.ReadByte()
		if err != nil || n == 0 {
			return nil, errors.New("invalid host")
		}
		b := make([]byte, int(n))
		if _, err = io.ReadFull(br, b); err != nil {
			return nil, err
		}
		host = string(b)
	case 1, 4:
		size := 4
		if req[3] == 4 {
			size = 16
		}
		b := make([]byte, size)
		if _, err = io.ReadFull(br, b); err != nil {
			return nil, err
		}
		host = net.IP(b).String()
	default:
		return nil, errors.New("invalid address")
	}
	if _, err = io.ReadFull(br, head); err != nil {
		return nil, err
	}
	up, err := dial(ctx, net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(head)))))
	if err != nil {
		e.Activity.Refused(RefusedSite)
		_, _ = c.Write([]byte{5, 2, 0, 1, 0, 0, 0, 0, 0, 0})
		return nil, err
	}
	_, err = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	if err != nil {
		up.Close()
		return nil, err
	}
	return up, nil
}

func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

// hostMatches reports whether host is site itself or a subdomain of it.
func hostMatches(host, site string) bool {
	host, site = normalizeHost(host), normalizeHost(site)
	return site != "" && (host == site || strings.HasSuffix(host, "."+site))
}

// winningSiteRoute returns the longest stored rule covering host, or nil.
func winningSiteRoute(routes []SiteRoute, host string) *SiteRoute {
	var best *SiteRoute
	for i := range routes {
		route := &routes[i]
		if hostMatches(host, route.Site) && (best == nil || len(normalizeHost(route.Site)) > len(normalizeHost(best.Site))) {
			best = route
		}
	}
	return best
}

// exitAllowed is the exit's own scope check (Link#257 FIX 2): excluded sites never
// exit here; otherwise the winning (most specific) site rule decides even when the
// main switch is on — a direct/openvibe-routed or other-machine site is refused at
// this exit — and with no winning rule the main switch alone decides.
//
// A rule exits here only when it names this device, the one Network approved the
// grant for, or "your own address": Network main sends the stored rules unresolved,
// with via "home", and its own open() counts a "home" rule as served by any of the
// owner's machines it approved, so "home" exits here too (Network#1572 resolves it to
// one device id, which then must be this one). "none" (no machine online) and another
// machine's id are refused. Network main also copies the main switch into a per-site
// route session's grant, so with the switch on a route session reaches unruled sites
// here as the main session does; only Network#1572 clears it for route sessions.
func exitAllowed(g Grant, link, address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	for _, s := range g.Excluded {
		if hostMatches(host, s) {
			return false
		}
	}
	if w := winningSiteRoute(g.SiteRoutes, host); w != nil {
		return link != "" && (w.Via == link || w.Via == "home") && g.Device() == link
	}
	return g.Enabled
}

// matchRoute returns the longest route whose site covers host, or nil when no route applies.
func matchRoute(routes []Route, host string) *Route {
	var best *Route
	for i := range routes {
		route := &routes[i]
		if route.Mode != "link" && route.Mode != "direct" && route.Mode != "wait" {
			continue
		}
		if hostMatches(host, route.Site) && (best == nil || len(normalizeHost(route.Site)) > len(normalizeHost(best.Site))) {
			best = route
		}
	}
	return best
}

// Bridge is bound to one isolated desk. It speaks an ordinary HTTP proxy to Chrome and the authenticated
// WebSocket byte pipe to Link. It never changes to a direct route after Link accepted a connection.
func statusOf(resp *http.Response) int {
	if resp == nil {
		return 0
	}
	return resp.StatusCode
}

// planHolder is the Bridge's current desk plan; a refresh swaps it whole so route edits and
// removals reach a running desk instead of only the next launch.
type planHolder struct {
	mu   sync.Mutex
	plan Plan
	// unbound is a warm browser's bridge before a lease took it (LateBridge): it serves nothing and dials nothing
	// until bind gives it the one plan it will carry.
	unbound bool
	// closed is set while the desk refuses or cannot be reached: no direct path of any kind (an
	// excluded site, a direct route or main mode, the "use OpenVibe's address" fallback) is used
	// until a plan Desk accepts arrives again. Link routes stay: the exit re-checks each of them
	// with Network every few seconds and closes them itself when Network refuses.
	closed bool
	// Every open connection, CONNECT tunnels and plain HTTP requests alike, with the way it was
	// dialed, so a plan change reapplies to connections that are already open.
	tunnels map[net.Conn]tunnel
}

type tunnelKind int

const (
	viaDirect   tunnelKind = iota // an excluded site, a direct route or a direct main mode
	viaLink                       // through a computer, under one session and credential
	viaFallback                   // the link route's computer was unreachable and the plan allows OpenVibe's address
)

type tunnel struct {
	host       string
	kind       tunnelKind
	session    string
	credential string
}

// decision is how a plan serves one host: "direct", "link" (with the session to use) or "wait".
type decision struct {
	mode                       string
	session, credential, relay string
}

// decide: an excluded site goes direct; otherwise the longest matching route decides, even over
// the main mode; with no route the main mode does. A main "wait" waits: it never dials an empty
// relay into the offline fallback. While the holder is closed every direct answer becomes a wait.
func decide(p Plan, closed bool, host string) decision {
	d := decision{mode: "wait"}
	excluded := false
	for _, s := range p.Excluded {
		if hostMatches(host, s) {
			excluded = true
		}
	}
	route := matchRoute(p.Routes, host)
	switch {
	case excluded:
		d.mode = "direct"
	case route != nil && route.Mode == "link":
		d = decision{mode: "link", session: route.Session, credential: route.Credential, relay: route.Relay}
	case route != nil:
		d.mode = route.Mode
	case p.Mode == "link":
		d = decision{mode: "link", session: p.Session, credential: p.Credential, relay: p.Relay}
	case p.Mode == "direct":
		d.mode = "direct"
	}
	if closed && d.mode == "direct" {
		d.mode = "wait"
	}
	return d
}

// stillServed reports whether a connection dialed as t may stay open under plan p: a direct one
// while the host is still direct, a link one while the host is still routed over the exact same
// session and credential, and a fallback one while that same route still allows OpenVibe's address.
func stillServed(p Plan, closed bool, t tunnel) bool {
	d := decide(p, closed, t.host)
	switch t.kind {
	case viaDirect:
		return d.mode == "direct"
	case viaLink:
		return d.mode == "link" && d.session == t.session && d.credential == t.credential
	case viaFallback:
		return !closed && p.Offline == "openvibe" && d.mode == "link" && d.session == t.session && d.credential == t.credential
	}
	return false
}

func (h *planHolder) get() (Plan, bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.plan, h.closed, h.unbound
}

// bind gives an unbound (warm) bridge its lease's plan, once: a second bind, for another lease, is refused.
func (h *planHolder) bind(p Plan) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.unbound {
		return errors.New("this desk's browsing plan is already bound")
	}
	h.plan, h.unbound = p, false
	return nil
}

// track registers an open connection, checked against the plan held now rather than the one it
// was dialed under: a refresh that landed while it was dialing applies to it as well. It reports
// false, and registers nothing, when the current plan no longer serves it this way.
func (h *planHolder) track(c net.Conn, t tunnel) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !stillServed(h.plan, h.closed, t) {
		return false
	}
	if h.tunnels == nil {
		h.tunnels = map[net.Conn]tunnel{}
	}
	h.tunnels[c] = t
	return true
}

func (h *planHolder) untrack(c net.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.tunnels, c)
}

// adopt swaps the held plan (and the closed state) whole and closes every open connection the new
// plan no longer serves the way it was dialed.
func (h *planHolder) adopt(p Plan, closed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.plan, h.closed = p, closed
	h.recheckLocked()
}

// failClosed keeps the held plan's link and wait answers but drops every direct path.
func (h *planHolder) failClosed() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	h.recheckLocked()
}

func (h *planHolder) recheckLocked() {
	for c, t := range h.tunnels {
		if !stillServed(h.plan, h.closed, t) {
			_ = c.Close()
			delete(h.tunnels, c)
		}
	}
}

// refreshOnce asks the desk for its plan. Only a plan Desk accepted is adopted, including a valid
// plan that waits for the computer (ErrWaiting); a refusal, an invalid plan or an outage fails closed.
func (h *planHolder) refreshOnce(refresh func() (Plan, error)) {
	fresh, err := refresh()
	if err == nil || errors.Is(err, ErrWaiting) {
		h.adopt(fresh, false)
		return
	}
	h.failClosed()
}

// rereadable reports whether reading the desk's plan again cannot cut what p carries. Network main
// issues a new credential on every read and refuses the old one at the exit's next re-check, so a
// re-read while p routes anything through a computer would close every connection there within
// seconds. Only a plan with no link path, or one whose Network keeps credentials stable, is re-read.
func rereadable(p Plan) bool {
	if p.StableCredentials {
		return true
	}
	if p.Mode == "link" {
		return false
	}
	for _, route := range p.Routes {
		if route.Mode == "link" {
			return false
		}
	}
	return true
}

// refreshEvery refreshes on every tick, whether or not the desk is making requests, so idle and
// busy connections alike follow a changed plan, as long as the plan it holds may be re-read.
func (h *planHolder) refreshEvery(ctx context.Context, refresh func() (Plan, error), ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			if p, _, _ := h.get(); rereadable(p) {
				h.refreshOnce(refresh)
			}
		}
	}
}

func Bridge(ctx context.Context, listener net.Listener, p Plan, testDial ...DialFunc) *http.Server {
	return bridge(ctx, listener, &planHolder{plan: p}, testDial...)
}

// BridgeWithRefresh is Bridge with a live plan source (the desk client), asked every five seconds
// on its own, so a removed, reassigned or excluded route also closes the connections already open.
// A plan that holds a link credential is not re-read unless Network keeps credentials stable
// (rereadable); the exit still re-checks each such connection with Network every five seconds.
func BridgeWithRefresh(ctx context.Context, listener net.Listener, p Plan, refresh func() (Plan, error), testDial ...DialFunc) *http.Server {
	ticker := time.NewTicker(5 * time.Second)
	go func() { <-ctx.Done(); ticker.Stop() }()
	return bridgeWithTicks(ctx, listener, p, refresh, ticker.C, testDial...)
}

func bridgeWithTicks(ctx context.Context, listener net.Listener, p Plan, refresh func() (Plan, error), ticks <-chan time.Time, testDial ...DialFunc) *http.Server {
	holder := &planHolder{plan: p}
	go holder.refreshEvery(ctx, refresh, ticks)
	return bridge(ctx, listener, holder, testDial...)
}

// LateBridge is a warm browser's bridge (a desk host keeps one started before any lease): until bind gives
// it the plan of the one cloud desk that took it, it refuses every request and dials nothing, neither the relay nor a
// site. bind takes one plan, once: a second, for another lease, is refused, so two leases never share it.
func LateBridge(ctx context.Context, listener net.Listener, testDial ...DialFunc) (*http.Server, func(Plan) error) {
	holder := &planHolder{unbound: true}
	return bridge(ctx, listener, holder, testDial...), holder.bind
}

// LateBridgeWithRefresh is LateBridge whose bound desk then follows its plan as a cold desk's BridgeWithRefresh
// does: once bind(desk, plan) took the lease, refresh(desk) is asked every five seconds, so a removed, reassigned or
// excluded route reaches a warm browser too, under the same rereadable rule. Nothing is asked before the bind.
func LateBridgeWithRefresh(ctx context.Context, listener net.Listener, refresh func(desk string) (Plan, error), testDial ...DialFunc) (*http.Server, func(string, Plan) error) {
	return lateBridgeWithTicks(ctx, listener, refresh, func() <-chan time.Time {
		ticker := time.NewTicker(5 * time.Second)
		go func() { <-ctx.Done(); ticker.Stop() }()
		return ticker.C
	}, testDial...)
}

func lateBridgeWithTicks(ctx context.Context, listener net.Listener, refresh func(desk string) (Plan, error), ticks func() <-chan time.Time, testDial ...DialFunc) (*http.Server, func(string, Plan) error) {
	holder := &planHolder{unbound: true}
	bind := func(desk string, p Plan) error {
		if err := holder.bind(p); err != nil {
			return err
		}
		go holder.refreshEvery(ctx, func() (Plan, error) { return refresh(desk) }, ticks())
		return nil
	}
	return bridge(ctx, listener, holder, testDial...), bind
}

func bridge(ctx context.Context, listener net.Listener, holder *planHolder, testDial ...DialFunc) *http.Server {
	directDial := PublicDial
	if len(testDial) > 0 && testDial[0] != nil {
		directDial = testDial[0]
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, closed, unbound := holder.get()
		if unbound {
			http.Error(w, "This desk is not taken yet.", 503)
			return
		}
		var remote net.Conn
		host := r.URL.Hostname()
		if r.Method == "CONNECT" {
			host, _, _ = net.SplitHostPort(r.Host)
		}
		d := decide(p, closed, host)
		if d.mode == "wait" {
			http.Error(w, "Your computer is unavailable.", 503)
			return
		}
		session, credential := d.session, d.credential
		direct := d.mode == "direct"
		kind := viaDirect
		if !direct {
			kind = viaLink
			ws, resp, err := (&websocket.Dialer{HandshakeTimeout: 10 * time.Second}).DialContext(r.Context(), d.relay, http.Header{"X-OV-Session": {session}, "X-OV-Egress": {credential}})
			if err == nil {
				remote = &wsConn{Conn: ws}
			} else if p.Offline == "openvibe" && !closed && (resp == nil || resp.StatusCode == 503) {
				slog.Info("browsing: your computer is not reachable, using OpenVibe's address", "session", session, "host", host, "status", statusOf(resp))
				direct, kind = true, viaFallback
			} else {
				// 12-13: the reason a page failed with ERR_TUNNEL_CONNECTION_FAILED, on the desk's side.
				slog.Warn("browsing: the relay to your computer refused", "session", session, "host", host, "status", statusOf(resp), "err", err)
				http.Error(w, "Your computer is unavailable.", 503)
				return
			}
		}
		if direct {
			address := r.Host
			if r.Method != "CONNECT" && r.URL.Port() == "" {
				address = net.JoinHostPort(r.URL.Hostname(), "80")
			}
			var err error
			remote, err = directDial(r.Context(), address)
			if err != nil {
				http.Error(w, "Site unavailable", 403)
				return
			}
		}
		// The plan may have changed while this dialed: it is registered under the plan held now,
		// and refused if that plan no longer serves it this way.
		if !holder.track(remote, tunnel{host: host, kind: kind, session: session, credential: credential}) {
			_ = remote.Close()
			http.Error(w, "Your computer is unavailable.", 503)
			return
		}
		defer holder.untrack(remote)
		defer remote.Close()
		if !direct {
			r.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(session+":"+credential)))
			if err := r.WriteProxy(remote); err != nil {
				return
			}
		} else if r.Method != "CONNECT" {
			r.Header.Del("Proxy-Authorization")
			r.Close = true
			if err := r.Write(remote); err != nil {
				return
			}
		}
		if r.Method != "CONNECT" {
			response, err := http.ReadResponse(bufio.NewReader(remote), r)
			if err != nil {
				http.Error(w, "Site unavailable", 502)
				return
			}
			defer response.Body.Close()
			for k, v := range response.Header {
				w.Header()[k] = v
			}
			w.WriteHeader(response.StatusCode)
			_, _ = io.Copy(w, response.Body)
			return
		}
		client, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		if direct {
			_, _ = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		}
		done := make(chan struct{}, 1)
		go func() { _, _ = io.Copy(remote, buffer); _ = remote.Close(); _ = client.Close(); done <- struct{}{} }()
		_, _ = io.Copy(client, remote)
		_ = remote.Close()
		_ = client.Close()
		<-done
	})
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 32 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	go server.Serve(listener)
	go func() { <-ctx.Done(); _ = server.Close() }()
	return server
}

func BrowserArgs(address string) []string {
	host, _, _ := net.SplitHostPort(address)
	return []string{"--proxy-server=http://" + address, "--proxy-bypass-list=<-loopback>", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE " + host, "--force-webrtc-ip-handling-policy=disable_non_proxied_udp", "--disable-quic", "--disable-features=DnsOverHttps,UseDnsHttpsSvcbAlpn"}
}

func readRequest(br *bufio.Reader) (*http.Request, *bufio.Reader, error) {
	var header []byte
	for {
		line, err := br.ReadSlice('\n')
		if err != nil {
			return nil, br, err
		}
		header = append(header, line...)
		if len(header) > 32<<10 {
			return nil, br, errors.New("headers too large")
		}
		if string(line) == "\r\n" {
			break
		}
	}
	next := bufio.NewReader(io.MultiReader(bytes.NewReader(header), br))
	r, err := http.ReadRequest(next)
	return r, next, err
}
