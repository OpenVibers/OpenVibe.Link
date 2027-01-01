package restream

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/lockeropen"
)

func TestALendIsKeptHereAndSaysWhenItCarries(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2027, 1, 1, h, m, 0, 0, time.Local) }
	for _, c := range []struct {
		l    Lend
		now  time.Time
		open bool
		why  string
	}{
		{Lend{To: "sam", Places: 1}, at(3, 0), true, ""},
		{Lend{To: "sam", Places: 1, Hours: "18:00-23:00"}, at(18, 0), true, ""},
		{Lend{To: "sam", Places: 1, Hours: "18:00-23:00"}, at(23, 0), false, "outside the hours it is lent (18:00-23:00)"},
		{Lend{To: "sam", Places: 1, Hours: "22:00-02:00"}, at(1, 59), true, ""},
		{Lend{To: "sam", Places: 1, Hours: "22:00-02:00"}, at(12, 0), false, "outside the hours it is lent (22:00-02:00)"},
		{Lend{To: "sam", Places: 1, Until: at(12, 0)}, at(12, 0), false, "the lend ended"},
	} {
		if open, why := c.l.Open(c.now); open != c.open || why != c.why {
			t.Errorf("%+v at %s: %v %q", c.l, c.now.Format("15:04"), open, why)
		}
	}
	for _, bad := range []Lend{{To: "", Places: 1}, {To: "sam", Places: 0}, {To: "sam", Places: 1, UploadKbps: -1},
		{To: "sam", Places: 1, Hours: "18-23"}, {To: "sam", Places: 1, Hours: "18:00-18:00"}, {To: "sam/../x", Places: 1}} {
		if bad.Valid() == nil {
			t.Errorf("%+v was taken", bad)
		}
	}

	dir := t.TempDir()
	now := at(9, 0)
	if err := SaveLend(dir, Lend{To: "sam", Places: 1, Until: now}, now); err == nil {
		t.Fatal("an end already past is no lend")
	}
	if err := SaveLend(dir, Lend{To: " @Sam", Places: 3, UploadKbps: 6000}, now); err != nil {
		t.Fatal(err)
	}
	if err := SaveLend(dir, Lend{To: "sam", Places: 2}, now); err != nil {
		t.Fatal(err)
	}
	lends, err := LoadLends(dir)
	if err != nil || len(lends) != 1 || lends[0].To != "sam" || lends[0].Places != 2 || !lends[0].Since.Equal(now) {
		t.Fatalf("one lend a person, the newest: %+v %v", lends, err)
	}
	if st, _ := os.Stat(filepath.Join(dir, LendsFile)); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("the lends are the lender's only: %v", st.Mode())
	}
	if EndLend(dir, "kim") == nil || EndLend(dir, "@SAM") != nil {
		t.Fatal("ending names the lend")
	}
	if lends, _ := LoadLends(dir); len(lends) != 0 {
		t.Fatalf("ended: %+v", lends)
	}
}

func TestALentPlaceGoesOnlyOverTLSToAPublicAddress(t *testing.T) {
	s := New(Options{AllowPrivate: true})
	s.opt.Resolve = func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host == "home.example" {
			return []net.IPAddr{{IP: net.ParseIP("192.168.1.20")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	for server, want := range map[string]error{"rtmp://ingest.example/live": errLentTLS, "rtmps://home.example/live": errLentPublic} {
		if _, err := s.check(context.Background(), Place{Server: server, Key: "k", Lent: true}); err != want {
			t.Errorf("%s lent: %v", server, err)
		}
		if _, err := s.check(context.Background(), Place{Server: server, Key: "k"}); err != nil {
			t.Errorf("%s for the machine's own person, who allowed home addresses: %v", server, err)
		}
	}
	if tg, err := s.check(context.Background(), Place{Platform: "twitch", Server: "rtmp://live.twitch.example/app", Key: "k", Lent: true}); err != nil || !tg.tls {
		t.Fatalf("Twitch always goes over rtmps: %+v %v", tg, err)
	}
}

func TestALendsUploadLetsTheFirstPlacesGoAndTheRestWait(t *testing.T) {
	w := &ownWorker{s: New(Options{}), outs: map[string]*running{}, used: map[string]float64{},
		opt: OwnOptions{Lends: func() []Lend { return []Lend{{To: "sam", Places: 10, UploadKbps: 6000}} }}}
	run := func(id string, kbps float64) {
		i := w.s.add(id)
		w.s.set(i, func(st *State) { st.Kbps = kbps })
		w.outs[id] = &running{epoch: 1, idx: i}
	}
	outs := []output{{OutputID: "own", Desired: "run"}, {OutputID: "c", Desired: "run", For: "sam", Order: 2},
		{OutputID: "a", Desired: "run", For: "sam", Order: 0}, {OutputID: "b", Desired: "run", For: "Sam", Order: 1}}
	run("own", 20000) // the lender's own places never count against a lend
	run("a", 2500)
	run("b", 2500)
	if no := w.lent(outs); len(no) != 0 {
		t.Fatalf("5 of 6 Mbit/s used: the third may start and be measured: %+v", no)
	}
	run("c", 2500)
	no := w.lent(outs)
	if len(no) != 1 || no["c"].State != "waiting" || no["c"].LastError != "waits: the places before it use the lent upload of 6 Mbit/s" {
		t.Fatalf("the last in their order waits: %+v", no)
	}
	delete(w.outs, "c") // given back; it used 2.5 Mbit/s when it ran, so it waits until that fits
	if no := w.lent(outs); no["c"].State != "waiting" {
		t.Fatalf("it does not start again into the same limit: %+v", no)
	}
}

// The panel answers its requests at once: two saves, or End now beside a save for somebody else, must each keep what
// the other wrote, and an ended lend is never written back.
func TestTwoPanelCallsAtOnceNeitherLoseNorReviveALend(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = SaveLend(dir, Lend{To: fmt.Sprintf("p%02d", i), Places: 1}, now) }()
	}
	wg.Wait()
	if lends, err := LoadLends(dir); err != nil || len(lends) != 40 {
		t.Fatalf("40 lends made at once, %d kept (%v)", len(lends), err)
	}
	for i := range 50 {
		if err := SaveLend(dir, Lend{To: "sam", Places: 1}, now); err != nil {
			t.Fatal(err)
		}
		var ended error
		wg.Add(2)
		go func() { defer wg.Done(); ended = EndLend(dir, "sam") }()
		go func() { defer wg.Done(); _ = SaveLend(dir, Lend{To: fmt.Sprintf("x%02d", i), Places: 1}, now) }()
		wg.Wait()
		lends, _ := LoadLends(dir)
		if ended != nil || slices.ContainsFunc(lends, func(l Lend) bool { return l.To == "sam" }) ||
			!slices.ContainsFunc(lends, func(l Lend) bool { return l.To == fmt.Sprintf("x%02d", i) }) {
			t.Fatalf("End now said %v, and the lends are %d with sam or without x%02d", ended, len(lends), i)
		}
	}
}

// Places that have not sent yet have no measure: under an upload limit they start one at a time, never all at once
// past what was lent.
func TestALendsUploadStartsUnmeasuredPlacesOneAtATime(t *testing.T) {
	w := &ownWorker{s: New(Options{}), outs: map[string]*running{}, used: map[string]float64{},
		opt: OwnOptions{Lends: func() []Lend { return []Lend{{To: "sam", Places: 10, UploadKbps: 3000}} }}}
	outs := []output{{OutputID: "a", Desired: "run", For: "sam"}, {OutputID: "b", Desired: "run", For: "sam", Order: 1},
		{OutputID: "c", Desired: "run", For: "sam", Order: 2}}
	no := w.lent(outs)
	if _, ok := no["a"]; ok || no["b"].State != "waiting" || no["c"].State != "waiting" {
		t.Fatalf("the first goes, the rest wait until it is measured: %+v", no)
	}
	i := w.s.add("a")
	w.s.set(i, func(st *State) { st.Kbps = 1000 })
	w.outs["a"] = &running{epoch: 1, idx: i}
	no = w.lent(outs)
	if _, ok := no["b"]; ok || no["c"].State != "waiting" {
		t.Fatalf("a measured at 1 of 3 Mbit/s: b goes next, c still waits: %+v", no)
	}
	w.opt.Lends = func() []Lend { return []Lend{{To: "sam", Places: 10}} }
	if no := w.lent(outs); len(no) != 0 {
		t.Fatalf("no upload limit of its own: all go: %+v", no)
	}
}

// tlsPlatform is a platform's rtmps:// front: TLS for example.com (httptest's certificate) in front of a fake platform.
func tlsPlatform(t *testing.T, plain string) (addr string, roots *x509.CertPool) {
	ts := httptest.NewUnstartedServer(nil)
	ts.StartTLS()
	t.Cleanup(ts.Close)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", ts.TLS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	up := strings.TrimSuffix(strings.TrimPrefix(plain, "rtmp://"), "/live")
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				p, err := net.Dial("tcp", up)
				if err != nil {
					return
				}
				defer p.Close()
				go func() { _, _ = io.Copy(p, c); p.Close() }()
				_, _ = io.Copy(c, p)
			}()
		}
	}()
	roots = x509.NewCertPool()
	roots.AddCert(ts.Certificate())
	return ln.Addr().String(), roots
}

func TestALentMachineCarriesOnlyWhatTheLendAllowsAndStopsWhenItEnds(t *testing.T) {
	ff, clip := testClip(t)
	ownKey, samKey := "fake-own-key-111", "fake-sam-key-222"
	ownServer, ownEnded := fakePlatform(t, ff, ownKey)
	samPlain, samEnded := fakePlatform(t, ff, samKey)
	front, roots := tlsPlatform(t, samPlain)
	c := &coordinator{feed: fakeFeed(t, ff, clip)}
	c.outputs = func(k lockeropen.JWK) []map[string]any {
		sam := func(id string, order int, server string) map[string]any {
			return map[string]any{"output_id": id, "epoch": 1, "desired": "run", "order": order, "platform": "custom", "name": id,
				"for": "sam", "sealed": seal(t, k, "row_1", server, samKey)}
		}
		return []map[string]any{
			{"output_id": "own", "epoch": 1, "desired": "run", "order": 0, "platform": "custom", "name": "Mine", "sealed": seal(t, k, "row_1", ownServer, ownKey)},
			sam("sam_home", 0, "rtmps://home.example/live"),
			sam("sam_live", 1, "rtmps://example.com/live"),
			sam("sam_third", 2, "rtmps://example.com/live"),
			{"output_id": "sam_here", "epoch": 1, "desired": "run", "order": 3, "platform": "custom", "name": "home", "for": "sam", "keys_here": true},
			{"output_id": "kim", "epoch": 1, "desired": "run", "order": 0, "platform": "custom", "name": "Kim", "for": "kim",
				"sealed": seal(t, k, "row_1", "rtmps://example.com/live", "fake-kim-key")},
		}
	}
	srv := httptest.NewServer(c)
	defer srv.Close()
	var lends atomic.Pointer[[]Lend]
	lends.Store(&[]Lend{{To: "sam", Places: 2}})
	var mu sync.Mutex
	var spawned []string
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Machine: "lnk_test", Version: "test",
			Token: func(context.Context) (string, error) { return "node-token-test", nil },
			Lends: func() []Lend { return *lends.Load() },
			Sender: Options{FFmpeg: ff, AllowPrivate: true, Backoff: quickBackoff, roots: roots,
				Resolve: func(_ context.Context, host string) ([]net.IPAddr, error) {
					if host == "home.example" {
						return []net.IPAddr{{IP: net.ParseIP("192.168.1.20")}}, nil
					}
					return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
				},
				Dial: func(ctx context.Context, n, addr string) (net.Conn, error) {
					if addr == "93.184.216.34:443" {
						addr = front // example.com, as the platform's real address would be
					}
					return (&net.Dialer{}).DialContext(ctx, n, addr)
				},
				spawned: func(a []string) { mu.Lock(); spawned = append(spawned, strings.Join(a, " ")); mu.Unlock() }}})
	}()
	defer func() { cancel(); <-done }()

	waitFor(t, "the lender's own place and the borrower's go live", 40*time.Second, func() bool {
		l := c.last()
		return l["own"].State == "live" && l["sam_live"].State == "live" && l["sam_live"].OutMS > 0
	})
	l := c.last()
	for id, want := range map[string][2]string{
		"sam_live":  {"live", ""},
		"sam_home":  {"refused", "a lent machine sends only to public addresses"},
		"sam_third": {"waiting", "waits: this machine is lent for 2 places at once"},
		"sam_here":  {"refused", "a lent machine never keeps somebody else's keys"},
		"kim":       {"refused", "this machine is not lent to kim"},
	} {
		if l[id].State != want[0] || l[id].LastError != want[1] || l[id].For != strings.SplitN(id, "_", 2)[0] {
			t.Errorf("%s: %+v, want %v", id, l[id], want)
		}
	}
	c.mu.Lock()
	var reg map[string]json.RawMessage
	_ = json.Unmarshal(c.register, &reg)
	if !strings.Contains(string(reg["lends"]), `"open":true`) || !strings.Contains(string(reg["lends"]), `"to":"sam"`) {
		t.Errorf("OpenVibe is told the lend: %s", reg["lends"])
	}
	c.mu.Unlock()

	lends.Store(&[]Lend{}) // the lender presses End now in Link's panel
	select {
	case <-samEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("an ended lend stops the borrower's stream within one report")
	}
	waitFor(t, "the borrower's place is given back with the reason", 3*time.Second, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, s := range c.stops {
			if s["output_id"] == "sam_live" && s["reason"] == "this machine is not lent to sam" {
				return true
			}
		}
		return false
	})
	time.Sleep(500 * time.Millisecond)
	if l := c.last(); l["own"].State != "live" || l["sam_live"].State != "refused" {
		t.Fatalf("the lender's own place never notices: %+v", l)
	}
	select {
	case <-ownEnded:
		t.Fatal("the lender's own stream stopped")
	default:
	}
	mu.Lock()
	defer mu.Unlock()
	for _, line := range spawned {
		if strings.Contains(line, samKey) || strings.Contains(line, ownKey) {
			t.Fatalf("a key reached ffmpeg's command line: %s", line)
		}
	}
}
