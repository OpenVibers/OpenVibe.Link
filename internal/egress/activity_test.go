package egress

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
)

const activitySession, activityCredential = "sess_do_not_show_7f3a", "cccccccccccccccccccccccccccccccccccccccccc1"

// activityChain is a cloud desk's proxy (Bridge) → the relay → this computer's exit (Endpoint) → a site. confirm
// says whether Network confirms the session; siteDial replaces the exit's dial to the site; relayDown makes the relay
// answer 503 (this computer not reachable). The fallback dial (OpenVibe's address) goes to the same site.
type activityChain struct {
	act      *Activity
	proxy    *url.URL
	fallback *atomic.Int64
}

func newActivityChain(t *testing.T, confirm bool, siteDial DialFunc, relayDown bool, wrapExit ...func(net.Listener) net.Listener) activityChain {
	t.Helper()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "<title>Example Domain</title>")
	}))
	t.Cleanup(site.Close)
	toSite := func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", site.Listener.Addr().String())
	}
	if siteDial == nil {
		siteDial = toSite
	}
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if !confirm || b["session_id"] != activitySession || b["credential"] != activityCredential {
			w.WriteHeader(403)
			return
		}
		_ = json.NewEncoder(w).Encode(Grant{Session: activitySession, Link: "lnk_me", Enabled: true, Cap: 1 << 20, Expires: time.Now().Add(time.Minute).UnixMilli()})
	}))
	t.Cleanup(network.Close)
	budget, err := NewBudget(filepath.Join(t.TempDir(), "usage.json"))
	if err != nil {
		t.Fatal(err)
	}
	act := &Activity{}
	var relay http.Handler = &Endpoint{Client: &Client{Base: network.URL}, Link: "lnk_me", Budget: budget, Pause: func() bool { return false }, Dial: siteDial, Activity: act}
	if relayDown {
		relay = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
	}
	exit := httptest.NewUnstartedServer(relay)
	for _, w := range wrapExit {
		exit.Listener = w(exit.Listener)
	}
	exit.Start()
	t.Cleanup(exit.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	fallback := &atomic.Int64{}
	server := Bridge(ctx, listener, Plan{Mode: "link", Relay: "ws" + strings.TrimPrefix(exit.URL, "http") + "/__ov_egress",
		Session: activitySession, Credential: activityCredential, Offline: "openvibe"},
		func(ctx context.Context, a string) (net.Conn, error) { fallback.Add(1); return toSite(ctx, a) })
	t.Cleanup(func() { _ = server.Close() })
	return activityChain{act: act, proxy: &url.URL{Scheme: "http", Host: listener.Addr().String()}, fallback: fallback}
}

// load fetches a page the way the desk's Chrome does, through --proxy-server.
func (c activityChain) load(t *testing.T) (int, string) {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(c.proxy), DisableKeepAlives: true}}
	resp, err := client.Get("http://web.example/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// The owner's status must tell a page that came through their computer from one that came by OpenVibe's address:
// both load the same page, only the first is carried here.
func TestActivityTellsCarriedFromFallback(t *testing.T) {
	through := newActivityChain(t, true, nil, false)
	if code, body := through.load(t); code != 200 || !strings.Contains(body, "Example Domain") {
		t.Fatalf("page through this computer: %d %q", code, body)
	}
	s := through.act.Status()
	if s.Carried != 1 || s.LastCarriedAt == "" || s.Refused != 0 || through.fallback.Load() != 0 {
		t.Fatalf("through this computer: %+v, fallback dials %d", s, through.fallback.Load())
	}

	fallback := newActivityChain(t, true, nil, true)
	if code, body := fallback.load(t); code != 200 || !strings.Contains(body, "Example Domain") {
		t.Fatalf("page by OpenVibe's address: %d %q", code, body)
	}
	if s := fallback.act.Status(); s.Carried != 0 || s.LastCarriedAt != "" || fallback.fallback.Load() != 1 {
		t.Fatalf("a fallback page was counted as carried by this computer: %+v", s)
	}
}

// Every refusal is counted with its reason and nothing is counted as carried.
func TestActivityCountsRefusalsWithReason(t *testing.T) {
	for _, tc := range []struct {
		name    string
		confirm bool
		dial    DialFunc
		want    string
	}{
		{"session not confirmed", false, nil, RefusedNotConfirmed},
		{"site refused", true, func(context.Context, string) (net.Conn, error) { return nil, errors.New("private address") }, RefusedSite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newActivityChain(t, tc.confirm, tc.dial, false)
			if code, _ := c.load(t); code == 200 {
				t.Fatal("a refused page loaded")
			}
			s := c.act.Status()
			if s.Refused != 1 || s.LastRefused != tc.want || s.LastRefusedAt == "" || s.Carried != 0 || c.fallback.Load() != 0 {
				t.Fatalf("%+v, fallback dials %d", s, c.fallback.Load())
			}
		})
	}
}

// Two pages at once are two carried connections; the status never names the session, credential or site.
func TestActivityConcurrentAndPrivate(t *testing.T) {
	c := newActivityChain(t, true, nil, false)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); c.load(t) }()
	}
	wg.Wait()
	s := c.act.Status()
	if s.Carried != 2 {
		t.Fatalf("carried %d, want 2", s.Carried)
	}
	raw, _ := json.Marshal(s)
	for _, secret := range []string{activitySession, activityCredential, "web.example", "lnk_me"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("status shows %q: %s", secret, raw)
		}
	}
}

func TestActivityReadiness(t *testing.T) {
	a := &Activity{}
	if s := a.Status(); s.State != "not ready" || s.Problem != "connecting to OpenVibe's relay" {
		t.Fatalf("before the relay: %+v", s)
	}
	a.setReady(true, "")
	if s := a.Status(); s.State != "ready" || s.Problem != "" {
		t.Fatalf("ready: %+v", s)
	}
	// A Serve error is shown only when it is one of Serve's own plain words.
	a.setReady(false, plainProblem(errors.New("Link connection refused")))
	if s := a.Status(); s.State != "not ready" || s.Problem != "Link connection refused" {
		t.Fatalf("refused: %+v", s)
	}
	a.setReady(false, plainProblem(errors.New("dial tcp 10.0.0.7:443: connection refused")))
	if s := a.Status(); s.Problem != "reconnecting to OpenVibe's relay" {
		t.Fatalf("an address leaked into the status: %+v", s)
	}
	var none *Activity
	none.Carried()
	none.Refused(RefusedPaused)
	none.setReady(true, "")
}

// A page the desk has is already counted: the count is taken before the site's bytes go back to the desk, so
// `status` read right after a page loaded never says fewer (it used to come after the write, and 12 pages at once
// could show as 11). The exit's side of the relay is watched: when the count is taken, no page byte has left yet.
func TestActivityCountedBeforeTheDeskHasThePage(t *testing.T) {
	sent := &sentToDesk{}
	c := newActivityChain(t, true, nil, false, func(l net.Listener) net.Listener { return &watchedListener{Listener: l, sent: sent} })
	counted := 0
	c.act.Now = func() time.Time {
		counted++
		if sent.has("Example Domain") {
			t.Error("the page went back to the desk before it was counted as carried")
		}
		return time.Now()
	}
	if code, body := c.load(t); code != 200 || !strings.Contains(body, "Example Domain") {
		t.Fatalf("page: %d %q", code, body)
	}
	if s := c.act.Status(); s.Carried != 1 || counted != 1 || !sent.has("Example Domain") {
		t.Fatalf("%+v, counted %d", s, counted)
	}
}

// sentToDesk is every byte the exit wrote towards the relay (the desk's side).
type sentToDesk struct {
	mu  sync.Mutex
	buf []byte
}

func (s *sentToDesk) has(text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Contains(string(s.buf), text)
}

type watchedListener struct {
	net.Listener
	sent *sentToDesk
}

func (l *watchedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &watchedConn{Conn: c, sent: l.sent}, nil
}

type watchedConn struct {
	net.Conn
	sent *sentToDesk
}

func (c *watchedConn) Write(b []byte) (int, error) {
	c.sent.mu.Lock()
	c.sent.buf = append(c.sent.buf, b...)
	c.sent.mu.Unlock()
	return c.Conn.Write(b)
}

type activityTokens struct{}

func (activityTokens) Token(context.Context) (credentials.Secret, error) {
	return credentials.NewSecret("node-token"), nil
}

// "ready for your cloud desks" only once Network took this computer's relay address: desks are routed here only after
// a heartbeat it accepted (selectRoute: checked within 45 s). A refused, failed or late heartbeat is not ready.
func TestRelayReadyOnlyOnceNetworkTookTheAddress(t *testing.T) {
	answer := make(chan int, 1)
	reached := make(chan struct{}, 1)
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.URL.Path != "/api/v1/link/self/egress/heartbeat" || r.Header.Get("Authorization") != "Bearer node-token" {
			w.WriteHeader(400)
			return
		}
		reached <- struct{}{}
		w.WriteHeader(<-answer)
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(network.Close)
	client := &Client{Base: network.URL, Tokens: activityTokens{}}
	act := &Activity{}
	r := &relayState{act: act}
	beat := func(code int) {
		answer <- code
		r.heartbeat(context.Background(), client, "wss://x.openvibe.link/__ov_egress")
		<-reached
	}

	r.connected()
	if s := act.Status(); s.State != "not ready" || s.Problem != "waiting for OpenVibe's network to take this computer's connection" {
		t.Fatalf("ready before Network took the address: %+v", s)
	}
	for _, code := range []int{403, 503} {
		beat(code)
		if s := act.Status(); s.State != "not ready" || s.Problem != NotAccepted {
			t.Fatalf("heartbeat answered %d: %+v", code, s)
		}
	}
	beat(200)
	if s := act.Status(); s.State != "ready" {
		t.Fatalf("Network took the address: %+v", s)
	}
	// A heartbeat that fails later takes ready back.
	beat(500)
	if s := act.Status(); s.State != "not ready" {
		t.Fatalf("a failed heartbeat left it ready: %+v", s)
	}

	// The relay drops while a heartbeat is on its way; its late 200 does not make the status ready again.
	beat(200)
	done := make(chan struct{})
	go func() { r.heartbeat(context.Background(), client, "wss://x.openvibe.link/__ov_egress"); close(done) }()
	<-reached
	r.disconnected()
	answer <- 200
	<-done
	if s := act.Status(); s.State != "not ready" {
		t.Fatalf("a late heartbeat answer revived a dropped relay: %+v", s)
	}
	// Not connected: no heartbeat is sent at all.
	r.heartbeat(context.Background(), client, "wss://x.openvibe.link/__ov_egress")
	select {
	case <-reached:
		t.Fatal("a heartbeat went out while the relay was down")
	default:
	}
}

// A usage file that cannot be read at all (here a folder where the file should be) says so, like a damaged one, not
// "reconnecting to OpenVibe's relay": the exit refuses service until the owner repairs it, and nothing is reconnecting.
func TestActivityUnreadableUsageSaysSo(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "link-egress-usage.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	act := &Activity{}
	act.setReady(false, plainProblem(Serve(context.Background(), &credentials.Credentials{Principal: "lnk_me"}, dir, act, nil)))
	if s := act.Status(); s.State != "not ready" || s.Problem != "browsing usage could not be read" {
		t.Fatalf("%+v", s)
	}
}
