package restream

import (
	"context"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/egress"
)

func TestTheStricterLimitHoldsAndTheLastPlacesWait(t *testing.T) {
	here, web := Limits{UploadKbps: 6000, Places: 5}, Limits{UploadKbps: 9000, Places: 3, DayGB: 20}
	if got := Stricter(here, web); got != (Limits{UploadKbps: 6000, Places: 3, DayGB: 20}) {
		t.Fatalf("stricter: %+v", got)
	}
	if got := Stricter(Limits{}, Limits{MonthGB: 100}); got.MonthGB != 100 {
		t.Fatalf("no limit here loses to a limit on the web: %+v", got)
	}
	cases := []struct {
		here, web  Limits
		rank, in   int
		day, month int64
		counted    bool
		want       string
	}{
		{here, web, 0, 2000, 0, 0, true, ""},
		{here, web, 2, 2000, 0, 0, true, ""}, // 3 × 2 Mbit/s fit in 6
		{here, Limits{}, 3, 2000, 0, 0, true, "waits: the places before it use the upload limit of 6 Mbit/s (set on this machine)"},
		{Limits{UploadKbps: 6000}, Limits{UploadKbps: 3000}, 1, 2000, 0, 0, true, "waits: the places before it use the upload limit of 3 Mbit/s (set on the web)"},
		{Limits{UploadKbps: 1500}, Limits{}, 0, 2000, 0, 0, true, "waits: the stream (2.0 Mbit/s) is more than the upload limit of 1.5 Mbit/s (set on this machine)"},
		{here, web, 3, 1000, 0, 0, true, "waits: at most 3 places (set on the web)"},
		{Limits{Places: 1}, Limits{Places: 4}, 1, 1000, 0, 0, true, "waits: at most 1 place (set on this machine)"}, // the web cannot raise it
		{here, Limits{}, 0, 0, 0, 0, true, "waits: measuring the stream first"},
		{Limits{}, web, 0, 1000, 20e9 - reserveChunk + 1, 0, true, "waits: today's 20 GB are used (set on the web)"},
		{Limits{}, web, 0, 1000, 20e9 - reserveChunk, 0, true, ""},
		{Limits{MonthGB: 0.5}, Limits{}, 0, 1000, 0, 5e8, true, "waits: this month's 0.5 GB are used (set on this machine)"},
		{Limits{}, web, 0, 1000, 0, 0, false, "waits: this machine's traffic is not counted, so today's limit cannot be held"},
	}
	for i, c := range cases {
		if got := why(c.here, c.web, c.rank, c.in, c.day, c.month, c.counted); got != c.want {
			t.Errorf("case %d: %q, want %q", i, got, c.want)
		}
	}
	s := New(Options{})
	for _, bad := range []Limits{{UploadKbps: -1}, {Places: -2}, {DayGB: -1}} {
		if s.SetLimits(Limits{}, bad) == nil || s.SetLimits(bad, Limits{}) == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
}

func TestThePictureGoesOutEverySecondOnlyWhileSomebodyLooks(t *testing.T) {
	s := New(Options{})
	var looking atomic.Bool
	var sent atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.report(ctx, looking.Load, func(Flow) { sent.Add(1) }, 10*time.Millisecond, 300*time.Millisecond)
	}()
	time.Sleep(450 * time.Millisecond)
	alone := sent.Load()
	looking.Store(true)
	time.Sleep(300 * time.Millisecond)
	cancel()
	<-done
	if alone < 1 || alone > 3 || sent.Load()-alone < 10 {
		t.Fatalf("sent %d with nobody looking (want 2), %d while looking (want about 30)", alone, sent.Load()-alone)
	}
}

// platformAgain is a fake platform that takes a publish again after each one ends, as a real one does. A listener
// that did not start waits a second before the next try.
func platformAgain(t *testing.T, ff, key string) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	stop := make(chan struct{})
	ended := make(chan struct{})
	t.Cleanup(func() { close(stop); <-ended })
	go func() {
		defer close(ended)
		for {
			cmd := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-listen", "1", "-i", "rtmp://127.0.0.1:"+port+"/live/"+key, "-c", "copy", "-f", "null", "-")
			if cmd.Start() == nil {
				exited := make(chan time.Time, 1)
				go func() { _ = cmd.Wait(); exited <- time.Now() }()
				started := time.Now()
				select {
				case <-stop:
					_ = cmd.Process.Kill()
					<-exited
					return
				case at := <-exited:
					if at.Sub(started) > time.Second {
						continue
					}
				}
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Second):
			}
		}
	}()
	return "rtmp://127.0.0.1:" + port + "/live"
}

func TestTheSenderHoldsItsLimitsAndCountsInTheOneBudget(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	// Every frame a key frame at a fixed rate, so what comes in is steady enough to measure.
	clip := filepath.Join(t.TempDir(), "clip.ts")
	if out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=64x36:rate=10",
		"-t", "2", "-c:v", "libx264", "-preset", "ultrafast", "-g", "1", "-f", "mpegts", clip).CombinedOutput(); err != nil {
		t.Fatalf("make a clip: %v %s", err, out)
	}
	budget, err := egress.NewBudget(filepath.Join(t.TempDir(), "link-egress-usage.json"))
	if err != nil {
		t.Fatal(err)
	}
	var places []Place
	for i, key := range []string{"fake-twitch-key", "fake-kick-key-x", "fake-youtube-key"} {
		places = append(places, Place{ID: "place" + itoa(i), Server: platformAgain(t, ff, key), Key: key})
	}
	s := New(Options{FFmpeg: ff, AllowPrivate: true, Budget: budget, tick: 250 * time.Millisecond,
		Backoff: Backoff{Base: 50 * time.Millisecond, Max: 200 * time.Millisecond, RapidCrash: time.Second, Stable: time.Minute, LiveAck: 20 * time.Second, MaxRestarts: 30, RapidGiveUp: 30}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, Source{URL: clip, Input: []string{"-re", "-stream_loop", "-1"}}, places) }()
	defer func() { cancel(); <-done }()

	until := func(what string, within time.Duration, want func(Flow) bool) Flow {
		t.Helper()
		deadline := time.Now().Add(within)
		for {
			f := s.Flow()
			if want(f) {
				return f
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %+v", what, f)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	states := func(want ...string) func(Flow) bool {
		return func(f Flow) bool {
			for i, st := range f.Places {
				if st.State != want[i] {
					return false
				}
			}
			return true
		}
	}
	f := until("every place goes live and the stream is measured", 30*time.Second, func(f Flow) bool {
		return states("live", "live", "live")(f) && f.InKbps > 0 && f.Places[2].OutKbps > 0
	})
	in := f.InKbps
	if f.OutKbps < 2*in {
		t.Fatalf("three places send about three times what comes in: %+v", f)
	}

	// Room for two and a half streams: the last place waits, the first two are not touched.
	if err := s.SetLimits(Limits{UploadKbps: in*5/2 + 1}, Limits{}); err != nil {
		t.Fatal(err)
	}
	f = until("the last place waits within 2 s", 2*time.Second, states("live", "live", "waiting"))
	if w := f.Places[2].Waits; !strings.Contains(w, "the places before it use the upload limit") || !strings.Contains(w, "(set on this machine)") {
		t.Fatalf("it says why: %q", w)
	}
	// The web can lower it, never raise what this machine set.
	_ = s.SetLimits(Limits{UploadKbps: in*5/2 + 1}, Limits{Places: 1})
	f = until("the web lowers it to one place", 2*time.Second, states("live", "waiting", "waiting"))
	if f.Places[1].Waits != "waits: at most 1 place (set on the web)" {
		t.Fatalf("%q", f.Places[1].Waits)
	}
	_ = s.SetLimits(Limits{Places: 1}, Limits{Places: 3})
	time.Sleep(time.Second)
	if f = s.Flow(); !states("live", "waiting", "waiting")(f) || f.Places[1].Waits != "waits: at most 1 place (set on this machine)" {
		t.Fatalf("the web raised a limit set on this machine: %+v", f)
	}
	if st := f.Places[0]; st.Attempts != 0 {
		t.Fatalf("the first place was never stopped for a limit: %+v", st)
	}
	// Raised here: the places come back, and waiting was never counted as a failed attempt.
	_ = s.SetLimits(Limits{}, Limits{})
	f = until("raised here, every place comes back", 30*time.Second, states("live", "live", "live"))
	for _, st := range f.Places {
		if st.Waits != "" {
			t.Fatalf("a live place still says it waits: %+v", st)
		}
	}

	// What went out is in the Link's one Budget; today's limit on the web holds every place, the first too.
	day, month := budget.Usage()
	if day <= 0 || day != month || f.DayBytes <= 0 {
		t.Fatalf("the bytes sent are counted in the one budget: day %d month %d flow %+v", day, month, f)
	}
	_ = s.SetLimits(Limits{}, Limits{DayGB: float64(day) / 1e9})
	f = until("today's limit holds every place", 2*time.Second, states("waiting", "waiting", "waiting"))
	if !strings.HasPrefix(f.Places[0].Waits, "waits: today's ") || !strings.HasSuffix(f.Places[0].Waits, " GB are used (set on the web)") {
		t.Fatalf("%q", f.Places[0].Waits)
	}
}
