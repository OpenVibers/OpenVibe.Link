package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/panel"
	"github.com/OpenVibers/OpenVibe.Link/internal/restream"
)

// The window's restream section comes from this machine's files only: the switch is off until set here, "about N
// places" needs the person's own test, and the warning counts the places still meant to send.
func TestRestreamPanelReadsThisMachinesFiles(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	ff := restream.FFmpeg{Install: "sudo apt install ffmpeg"}
	r := restreamPanel(dir, ff, now)
	if r.AllowPrivate || r.Source != "" || r.UploadKbps != 0 || r.Fits != 0 || r.Warning != "" || r.Install != ff.Install {
		t.Fatalf("nothing set yet: %+v", r)
	}
	if err := restream.SaveSettings(dir, restream.Settings{Upload: &restream.Upload{Kbps: 20000, At: now}}); err != nil {
		t.Fatal(err)
	}
	snap := restream.Snapshot{Source: restream.SourceHere, Keys: restream.KeysHere, UploadKbps: 12000, QualityKbps: 6000, At: now,
		Places: []restream.State{{Place: "a", State: "live"}, {Place: "b", State: "live"}, {Place: "c", State: "retrying"}, {Place: "d", State: "refused"}}}
	if err := restream.WriteSnapshot(dir, snap); err != nil {
		t.Fatal(err)
	}
	r = restreamPanel(dir, ff, now)
	if r.Source != restream.SourceHere || r.Keys != restream.KeysHere || len(r.Places) != 4 || r.UploadInUseKbps != 12000 || r.Fits != 2 ||
		r.Warning != "3 places are on, and your upload carries about 2 at 6 Mbit/s. Turn some off before you start, or the last ones will stutter." {
		t.Fatalf("sending: %+v", r)
	}
	if r := restreamPanel(dir, ff, now.Add(time.Minute)); r.Source != "" || r.Places != nil || r.Warning != "" {
		t.Fatalf("an old snapshot is not sending: %+v", r)
	}
}

// The test is refused while a restream sends, and its result is kept next to the switch without touching it.
func TestUploadTestKeepsItsResultAndWaitsForSendingToStop(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := restream.SaveSettings(dir, restream.Settings{AllowPrivate: true}); err != nil {
		t.Fatal(err)
	}
	if err := restream.WriteSnapshot(dir, restream.Snapshot{Source: restream.SourceOpenVibe, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := uploadTest(context.Background(), dir, srv.URL, srv.Client()); err == nil || !strings.HasPrefix(err.Error(), "stop sending first") || hits.Load() != 0 {
		t.Fatalf("while sending: %v, %d requests", err, hits.Load())
	}
	if err := restream.WriteSnapshot(dir, restream.Snapshot{Source: restream.SourceOpenVibe, At: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	u, err := uploadTest(ctx, dir, srv.URL, srv.Client())
	if err != nil || u.Kbps <= 0 || hits.Load() != 1 {
		t.Fatalf("after sending: %+v %v", u, err)
	}
	if s := restream.LoadSettings(dir); !s.AllowPrivate || s.Upload == nil || s.Upload.Kbps != u.Kbps {
		t.Fatalf("kept: %+v", s)
	}
}

// A stop latched while the upload test runs ends it at once, like a file send, and keeps no result: the test is not
// left uploading for the rest of its 8 s after Pause or `openvibe-link stop`.
func TestAStopDuringTheUploadTestEndsItAndKeepsNothing(t *testing.T) {
	dir := t.TempDir()
	n, err := New(Options{Config: &config.Config{}, Paths: config.HomePaths(dir), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		CodesAgents: func() []panel.CodesAgent { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	var stopped atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 64<<10)
		for {
			if _, err := io.ReadFull(r.Body, buf); err != nil {
				break
			}
			if !stopped.Swap(true) {
				if _, err := n.latch.SetLocal(); err != nil { // what Pause and `openvibe-link stop` latch
					t.Error(err)
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	start := time.Now()
	u, err := n.watchedUploadTest(context.Background(), srv.URL, srv.Client())
	if !errors.Is(err, errPausedDuringTest) || u.Kbps != 0 || !stopped.Load() {
		t.Fatalf("a stop during the test: %+v %v", u, err)
	}
	if took := time.Since(start); took > restream.UploadTestFor/2 {
		t.Fatalf("the test went on for %s after the stop", took)
	}
	if s := restream.LoadSettings(n.opt.Paths.StateDir); s.Upload != nil {
		t.Fatalf("a stopped test was kept: %+v", s.Upload)
	}
	// Paused already: refused before a byte goes out.
	stopped.Store(false)
	if _, err := n.watchedUploadTest(context.Background(), srv.URL, srv.Client()); err == nil || err.Error() != "Link is paused: resume it first" || stopped.Load() {
		t.Fatalf("while paused: %v", err)
	}
}
