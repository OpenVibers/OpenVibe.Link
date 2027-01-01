package restream

import (
	"context"
	"crypto/tls"
	"crypto/x509"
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
	for server, want := range map[string]error{"rtmp://ingest.example/live": errLentTLS, "rtmps://home.example/live": errLentPublic,
		"srt://ingest.example:9000": errLentTLS} {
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

// lendWorker is an own worker with only what lent() reads: its sender, the outputs it holds and the lends kept here.
func lendWorker(lends ...Lend) *ownWorker {
	return &ownWorker{s: New(Options{}), outs: map[string]*held{}, used: map[string]float64{}, stale: map[string]int64{},
		problems: map[string]OutputState{}, opt: OwnOptions{Lends: func() []Lend { return lends }}}
}

func (w *ownWorker) runs(id string, kbps float64) {
	at := w.s.add(id)
	w.s.set(at, func(st *State) { st.Kbps = kbps })
	w.outs[id] = &held{epoch: 1, at: at, cancel: func() {}}
}

func borrowed(id, who string) heartOut { return heartOut{ID: id, Epoch: 1, Desired: "run", For: who} }

func TestALendsUploadLetsTheFirstPlacesGoAndTheRestWait(t *testing.T) {
	w := lendWorker(Lend{To: "sam", Places: 10, UploadKbps: 6000})
	outs := []heartOut{{ID: "own", Epoch: 1, Desired: "run"}, borrowed("a", "sam"), borrowed("b", "Sam"), borrowed("c", "@sam")}
	w.runs("own", 20000) // the lender's own places never count against a lend
	w.runs("a", 2500)
	w.runs("b", 2500)
	if no := w.lent(outs); len(no) != 0 {
		t.Fatalf("5 of 6 Mbit/s used: the third may start and be measured: %+v", no)
	}
	w.runs("c", 2500)
	no := w.lent(outs)
	if len(no) != 1 || no["c"].State != "waiting" || no["c"].LastError != "waits: the places before it use the lent upload of 6 Mbit/s" ||
		no["c"].Waits != no["c"].LastError || no["c"].For != "sam" {
		t.Fatalf("the last in their order waits: %+v", no)
	}
	w.stop("c") // given back; it used 2.5 Mbit/s when it ran, so it waits until that fits
	if no := w.lent(outs); no["c"].State != "waiting" {
		t.Fatalf("it does not start again into the same limit: %+v", no)
	}
	if no := w.lent([]heartOut{borrowed("kim_1", "kim"), {ID: "gone", Epoch: 1, Desired: "stop", For: "kim"}}); len(no) != 1 ||
		no["kim_1"].State != "refused" || no["kim_1"].LastError != "this machine is not lent to kim" {
		t.Fatalf("somebody it is not lent to is refused; an output not to run is not counted: %+v", no)
	}
	if (&ownWorker{s: New(Options{}), outs: map[string]*held{}, used: map[string]float64{}, stale: map[string]int64{}}).lent(outs)["a"].State != "refused" {
		t.Fatal("a run without lends carries nobody else's places")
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
	w := lendWorker(Lend{To: "sam", Places: 10, UploadKbps: 3000})
	outs := []heartOut{borrowed("a", "sam"), borrowed("b", "sam"), borrowed("c", "sam")}
	no := w.lent(outs)
	if _, ok := no["a"]; ok || no["b"].State != "waiting" || no["c"].State != "waiting" {
		t.Fatalf("the first goes, the rest wait until it is measured: %+v", no)
	}
	w.runs("a", 1000)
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
	f := &fakeOpenRestream{ff: ff, clip: clip, notApplied: map[string]bool{}}
	f.outputs = func(mk string) []map[string]any {
		out := func(id, who, server, key string) map[string]any {
			o := map[string]any{"id": id, "epoch": 1, "session_id": "ses_1", "desired": "run", "feed": "/api/v1/own-machine/wkr_1/sessions/ses_1/feed",
				"destination": map[string]any{"platform": "custom", "name": id, "server_url": server},
				"sealed":      map[string]any{"stream_key": sealTo(t, mk, key, "wkr_1/"+id+"/1/stream_key")}}
			if who != "" {
				o["for"] = who
			}
			return o
		}
		return []map[string]any{
			out("own", "", ownServer, ownKey),
			out("sam_home", "sam", "rtmps://home.example/live", samKey),
			out("sam_live", "sam", "rtmps://example.com/live", samKey),
			out("sam_srt", "sam", "srt://example.com:9000", samKey),
			out("sam_third", "sam", "rtmps://example.com/live", samKey),
			out("kim", "kim", "rtmps://example.com/live", "fake-kim-key"),
		}
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	var lends atomic.Pointer[[]Lend]
	lends.Store(&[]Lend{{To: "sam", Places: 3}})
	var mu sync.Mutex
	var spawned []string
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Name: "Alex's PC", Version: "test",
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
				spawned: func(_ context.Context, a []string) {
					mu.Lock()
					spawned = append(spawned, strings.Join(a, " "))
					mu.Unlock()
				}}})
	}()
	defer func() { cancel(); <-done }()

	waitFor(t, "the lender's own place and the borrower's go live", 40*time.Second, func() bool {
		return f.last("own").State == "live" && f.last("sam_live").State == "live" && f.last("sam_live").Progress["kbps"].(float64) > 0
	})
	for id, want := range map[string][2]string{
		"sam_live":  {"live", ""},
		"sam_home":  {"failed", "a lent machine sends only to public addresses"},
		"sam_srt":   {"failed", "a lent machine sends only over rtmps://, so the key cannot be read on its line"},
		"sam_third": {"error", "waits: this machine is lent for 3 places at once"},
		"kim":       {"failed", "this machine is not lent to kim"},
	} {
		if r := f.last(id); r.State != want[0] || r.LastError != want[1] {
			t.Errorf("%s: %+v, want %v", id, r, want)
		}
	}
	f.mu.Lock()
	if said := fmt.Sprint(f.lends); !strings.Contains(said, "to:sam") || !strings.Contains(said, "open:true") {
		t.Errorf("OpenRestream is told the lend: %s", said)
	}
	f.mu.Unlock()

	lends.Store(&[]Lend{}) // the lender presses End now in Link's panel
	ended(t, samEnded, 5*time.Second, "an ended lend stops the borrower's stream within one heartbeat")
	waitFor(t, "the borrower's place is given back with the reason", 3*time.Second, func() bool {
		r := f.last("sam_live")
		return r.State == "failed" && r.LastError == "this machine is not lent to sam"
	})
	if r := f.last("own"); r.State != "live" {
		t.Fatalf("the lender's own place never notices: %+v", r)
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
