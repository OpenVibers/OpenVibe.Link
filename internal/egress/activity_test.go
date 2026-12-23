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
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

func newActivityChain(t *testing.T, confirm bool, siteDial DialFunc, relayDown bool) activityChain {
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
	exit := httptest.NewServer(relay)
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
