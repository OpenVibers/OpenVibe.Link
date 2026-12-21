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
}

func (e *Endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/__ov_egress" || r.Method != "GET" {
		http.Error(w, "refused", 403)
		return
	}
	session, credential := r.Header.Get("X-OV-Session"), r.Header.Get("X-OV-Egress")
	grant, err := e.Client.Open(r.Context(), session, credential, e.Link)
	// Why a browsing session was refused, in the log (12-13: QA's sessions failed with ERR_TUNNEL_CONNECTION_FAILED twice
	// and nothing on either machine said why). The session id only; never the credential.
	if err != nil {
		slog.Warn("browsing through this computer refused: OpenVibe did not confirm the session", "session", session, "err", err)
		http.Error(w, "refused", 403)
		return
	}
	if e.Pause() {
		slog.Warn("browsing through this computer refused: paused (on battery or a metered connection)", "session", session)
		http.Error(w, "refused", 403)
		return
	}
	if e.Budget.Reserve(0, grant.Cap) != nil {
		slog.Warn("browsing through this computer refused: the month's limit is used", "session", session)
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
	ctx, cancel := context.WithCancel(r.Context())
	var currentCap atomic.Int64
	currentCap.Store(grant.Cap)
	// The scope consulted by dial is the CURRENT grant: each successful re-open
	// replaces it whole, so edits, removals and reassignments apply to new dials
	// on this already-open session (Link#257 FIX 2).
	var current atomic.Value
	current.Store(grant)
	// The address this connection dialed, so a grant change that stops
	// covering it closes the existing stream too (Network#1572), not only
	// future dials.
	var dialed atomic.Value
	defer cancel()
	// Revocation, a stop, opt-out and a newly reported battery state close existing streams too.
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				g, err := e.Client.Open(ctx, session, credential, e.Link)
				if err == nil {
					current.Store(g)
					if addr, ok := dialed.Load().(string); ok && addr != "" && !exitAllowed(g, e.Link, addr) {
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
	if dial == nil {
		dial = PublicDial
	}
	// The exit enforces the current site scope itself, so a stale or bypassing desk cannot send an
	// excluded site through this computer, and a per-site route session (main switch off) can only
	// reach the sites its rule still covers. Network re-checks the same rules on every re-open.
	baseDial := dial
	dial = func(ctx context.Context, address string) (net.Conn, error) {
		if !exitAllowed(current.Load().(Grant), e.Link, address) {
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
		upstream, br, err = e.http(ctx, conn, br, session, credential, dial, grant.Cap)
	}
	if err != nil {
		return
	}
	defer upstream.Close()
	go func() { <-ctx.Done(); _ = upstream.Close() }()
	_ = conn.SetReadDeadline(time.Time{})
	copyBudget := func(dst net.Conn, src io.Reader) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				if e.Budget.Reserve(int64(n), currentCap.Load()) != nil {
					return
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
	go func() { copyBudget(upstream, br); _ = upstream.Close(); _ = conn.Close(); done <- struct{}{} }()
	copyBudget(conn, upstream)
	_ = conn.Close()
	_ = upstream.Close()
	<-done
}
func (e *Endpoint) http(ctx context.Context, c net.Conn, br *bufio.Reader, session, credential string, dial DialFunc, cap int64) (net.Conn, *bufio.Reader, error) {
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
		err = r.Write(&budgetWriter{Writer: upstream, budget: e.Budget, cap: cap})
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
}

func (w *budgetWriter) Write(b []byte) (int, error) {
	if err := w.budget.Reserve(int64(len(b)), w.cap); err != nil {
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
		return w.Via == "home" || w.Via == link || (g.Device() != "" && w.Via == g.Device())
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
	mu       sync.RWMutex
	plan     Plan
	lastTry  time.Time
	refresh  func() (Plan, error)
	refreshM sync.Mutex
	// Open direct tunnels by connection, with the host they dialed, so a plan
	// change that stops covering a host closes its tunnel (Link#257 FIX 3).
	directMu sync.Mutex
	direct   map[net.Conn]string
	// Open link tunnels with the session/credential they were dialed under, so
	// a changed or removed routing rule reapplies to existing connections too
	// (Network#1572): a rule that no longer routes this host over this exact
	// session closes the tunnel and the reconnect follows the new plan.
	linkMu sync.Mutex
	link   map[net.Conn]linkTunnel
}

type linkTunnel struct {
	host       string
	session    string
	credential string
}

func (h *planHolder) trackLink(c net.Conn, host, session, credential string) {
	h.linkMu.Lock()
	defer h.linkMu.Unlock()
	if h.link == nil {
		h.link = map[net.Conn]linkTunnel{}
	}
	h.link[c] = linkTunnel{host: host, session: session, credential: credential}
}

func (h *planHolder) untrackLink(c net.Conn) {
	h.linkMu.Lock()
	defer h.linkMu.Unlock()
	delete(h.link, c)
}

// linkStillRouted reports whether plan p still routes host over the exact
// session/credential this tunnel was dialed with.
func linkStillRouted(p Plan, host, session, credential string) bool {
	for _, s := range p.Excluded {
		if hostMatches(host, s) {
			return false
		}
	}
	if route := matchRoute(p.Routes, host); route != nil {
		return route.Mode == "link" && route.Session == session && route.Credential == credential
	}
	return p.Mode == "link" && p.Session == session && p.Credential == credential
}

func (h *planHolder) trackDirect(c net.Conn, host string) {
	h.directMu.Lock()
	defer h.directMu.Unlock()
	if h.direct == nil {
		h.direct = map[net.Conn]string{}
	}
	h.direct[c] = host
}

func (h *planHolder) untrackDirect(c net.Conn) {
	h.directMu.Lock()
	defer h.directMu.Unlock()
	delete(h.direct, c)
}

// directHost reports whether host is served direct under plan (excluded sites
// stay direct; otherwise the winning route, else the main mode, decides).
func directHost(p Plan, host string) bool {
	for _, s := range p.Excluded {
		if hostMatches(host, s) {
			return true
		}
	}
	if route := matchRoute(p.Routes, host); route != nil {
		return route.Mode == "direct"
	}
	return p.Mode == "direct"
}

// adopt swaps the held plan whole and closes tunnels the new plan no longer
// covers the way they were dialed: direct tunnels whose host lost direct
// coverage, and link tunnels whose rule changed or was removed.
func (h *planHolder) adopt(p Plan) {
	h.mu.Lock()
	h.plan = p
	h.mu.Unlock()
	h.directMu.Lock()
	for c, host := range h.direct {
		if !directHost(p, host) {
			_ = c.Close()
			delete(h.direct, c)
		}
	}
	h.directMu.Unlock()
	h.linkMu.Lock()
	defer h.linkMu.Unlock()
	for c, t := range h.link {
		if !linkStillRouted(p, t.host, t.session, t.credential) {
			_ = c.Close()
			delete(h.link, c)
		}
	}
}

// stripDirectRoutes is the fail-closed plan held while the desk refuses or
// cannot be reached: no direct coverage survives a refusal (Link#257 FIX 3).
func stripDirectRoutes(p Plan) Plan {
	if p.Mode == "direct" {
		p.Mode = "link"
	}
	routes := p.Routes[:0]
	for _, r := range p.Routes {
		if r.Mode != "direct" {
			routes = append(routes, r)
		}
	}
	p.Routes = routes
	return p
}

func (h *planHolder) get(ctx context.Context) Plan {
	if h.refresh != nil {
		h.refreshM.Lock()
		if time.Since(h.lastTry) > 5*time.Second {
			h.lastTry = time.Now()
			if fresh, err := h.refresh(); err == nil || fresh.Mode != "" {
				h.adopt(fresh)
			} else {
				h.adopt(stripDirectRoutes(h.plan))
			}
		}
		h.refreshM.Unlock()
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.plan
}

func Bridge(ctx context.Context, listener net.Listener, p Plan, testDial ...DialFunc) *http.Server {
	return bridge(ctx, listener, &planHolder{plan: p}, testDial...)
}

// BridgeWithRefresh is Bridge with a live plan source (the desk client), consulted at most every
// five seconds so a removed or reassigned route stops applying to a desk that is already running.
func BridgeWithRefresh(ctx context.Context, listener net.Listener, p Plan, refresh func() (Plan, error), testDial ...DialFunc) *http.Server {
	return bridge(ctx, listener, &planHolder{plan: p, refresh: refresh}, testDial...)
}

func bridge(ctx context.Context, listener net.Listener, holder *planHolder, testDial ...DialFunc) *http.Server {
	directDial := PublicDial
	if len(testDial) > 0 && testDial[0] != nil {
		directDial = testDial[0]
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := holder.get(r.Context())
		var remote net.Conn
		host := r.URL.Hostname()
		if r.Method == "CONNECT" {
			host, _, _ = net.SplitHostPort(r.Host)
		}
		session, credential, relay := p.Session, p.Credential, p.Relay
		direct := p.Mode == "direct"
		excluded := false
		for _, s := range p.Excluded {
			if hostMatches(host, s) {
				excluded = true
			}
		}
		// Excluded sites still win; otherwise the longest matching route decides, even over the main mode.
		if excluded {
			direct = true
		} else if route := matchRoute(p.Routes, host); route != nil {
			switch route.Mode {
			case "link":
				direct, session, credential, relay = false, route.Session, route.Credential, route.Relay
			case "direct":
				direct = true
			case "wait":
				http.Error(w, "Your computer is unavailable.", 503)
				return
			}
		}
		if !direct {
			ws, resp, err := (&websocket.Dialer{HandshakeTimeout: 10 * time.Second}).DialContext(r.Context(), relay, http.Header{"X-OV-Session": {session}, "X-OV-Egress": {credential}})
			if err == nil {
				remote = &wsConn{Conn: ws}
			} else if p.Offline == "openvibe" && (resp == nil || resp.StatusCode == 503) {
				slog.Info("browsing: your computer is not reachable, using OpenVibe's address", "session", session, "host", host, "status", statusOf(resp))
				direct = true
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
			holder.trackDirect(remote, host)
			defer holder.untrackDirect(remote)
		} else {
			holder.trackLink(remote, host, session, credential)
			defer holder.untrackLink(remote)
		}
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
