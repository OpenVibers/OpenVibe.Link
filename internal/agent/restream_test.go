package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/panel"
	"github.com/OpenVibers/OpenVibe.Link/internal/restream"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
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

// On and not sending, the window says what the service waits for, in the words `restream status` uses; off or
// sending, it says nothing of waiting.
func TestRestreamPanelSaysWhatTheServiceWaitsFor(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	ff := restream.FFmpeg{Install: "sudo apt install ffmpeg"}
	if err := restream.WriteWait(dir, restream.Wait{For: restream.WaitFFmpeg, Do: ff.Install, At: now}); err != nil {
		t.Fatal(err)
	}
	if r := restreamPanel(dir, ff, now); r.Now != "" {
		t.Fatalf("off: %q", r.Now)
	}
	if err := restream.SaveSettings(dir, restream.Settings{Send: true}); err != nil {
		t.Fatal(err)
	}
	if r := restreamPanel(dir, ff, now); r.Now != "On. It waits for ffmpeg: sudo apt install ffmpeg. Link tries again every minute." {
		t.Fatalf("on, waiting: %q", r.Now)
	}
	if err := restream.WriteSnapshot(dir, restream.Snapshot{Source: restream.SourceOpenVibe, Keys: restream.KeysSealed, At: now}); err != nil {
		t.Fatal(err)
	}
	if r := restreamPanel(dir, ff, now); r.Now != "" {
		t.Fatalf("sending: %q", r.Now)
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
	live := []restream.State{{Place: "Twitch", State: "live"}, {Place: "Kick", State: "failed"}}
	if err := restream.WriteSnapshot(dir, restream.Snapshot{Source: restream.SourceOpenVibe, Places: live, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := uploadTest(context.Background(), dir, srv.URL, srv.Client(), nil); err == nil || !strings.HasPrefix(err.Error(), "stop sending first") || hits.Load() != 0 {
		t.Fatalf("while sending: %v, %d requests", err, hits.Load())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Link's service on with no place to send to leaves the upload free: the test runs.
	if err := restream.WriteSnapshot(dir, restream.Snapshot{Source: restream.SourceOpenVibe, Places: live[1:], At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := uploadTest(ctx, dir, srv.URL, srv.Client(), nil); err != nil || hits.Load() != 1 {
		t.Fatalf("while on with no place sending: %v, %d requests", err, hits.Load())
	}
	if err := restream.WriteSnapshot(dir, restream.Snapshot{Source: restream.SourceOpenVibe, Places: live, At: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	u, err := uploadTest(ctx, dir, srv.URL, srv.Client(), nil)
	if err != nil || u.Kbps <= 0 || hits.Load() != 2 {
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

// A stop latched while the finished test waits for restream.json's lock (review of 13f68d97): the result was written
// once the lock came free, and the panel said nothing was kept. The stop is read again under the lock: nothing is kept,
// and that is what is said.
func TestAStopWhileTheResultWaitsForTheLockKeepsNothing(t *testing.T) {
	dir := t.TempDir()
	n, err := New(Options{Config: &config.Config{}, Paths: config.HomePaths(dir), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		CodesAgents: func() []panel.CodesAgent { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer srv.Close()
	state := n.opt.Paths.StateDir
	other, err := restream.Lock(filepath.Join(state, restream.SettingsLock)) // `restream on`, mid-change
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{}, 1)
	restream.LockWaits = func(string) { waiting <- struct{}{} }
	t.Cleanup(func() { restream.LockWaits = nil })
	type answer struct {
		u   restream.Upload
		err error
	}
	done := make(chan answer, 1)
	go func() {
		u, err := n.watchedUploadTest(context.Background(), srv.URL, srv.Client())
		done <- answer{u, err}
	}()
	select {
	case <-waiting:
	case a := <-done:
		t.Fatalf("the test did not wait for restream.json's lock: %+v %v", a.u, a.err)
	}
	if _, err := n.latch.SetLocal(); err != nil { // Pause, while the result waits
		t.Fatal(err)
	}
	other()
	a := <-done
	if !errors.Is(a.err, errPausedDuringTest) || a.u.Kbps != 0 {
		t.Fatalf("a stop before the result was written: %+v %v", a.u, a.err)
	}
	if s := restream.LoadSettings(state); s.Upload != nil {
		t.Fatalf("said nothing was kept, but kept %+v", s.Upload)
	}
}

// The panel's test and `openvibe-link restream test` are one test per machine (review of 13f68d97): the lock was only
// this process's, so a test from the terminal ran beside the panel's. It is now a lock file both take.
func TestThePanelsUploadTestIsRefusedWhileTheTerminalsRuns(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer srv.Close()
	dir := t.TempDir()
	other, ok, err := restream.TryLock(filepath.Join(dir, restream.UploadTestLock)) // `restream test`, running
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := uploadTest(context.Background(), dir, srv.URL, srv.Client(), nil); err == nil || err.Error() != "an upload test is already running" || hits.Load() != 0 {
		t.Fatalf("beside another test: %v, %d requests", err, hits.Load())
	}
	other()
	if _, err := uploadTest(context.Background(), dir, srv.URL, srv.Client(), nil); err != nil || hits.Load() != 1 {
		t.Fatalf("once it ended: %v, %d requests", err, hits.Load())
	}
}

// The panel's change of restream.json locked only this process (review of 9d4d7a50): `openvibe-link restream on|off`
// in another process could write between its read and its write and be lost. It now waits for the machine's lock.
func TestThePanelsRestreamChangeWaitsForAnotherProcesssChange(t *testing.T) {
	dir := t.TempDir()
	other, err := restream.Lock(filepath.Join(dir, restream.SettingsLock)) // `restream on`, mid-change
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{}, 1)
	restream.LockWaits = func(string) { waiting <- struct{}{} }
	t.Cleanup(func() { restream.LockWaits = nil })
	done := make(chan error, 1)
	go func() { done <- changeRestream(dir, func(s *restream.Settings) { s.AllowPrivate = true }) }()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("the panel wrote restream.json while another process was changing it (%v)", err)
	}
	if err := restream.SaveSettings(dir, restream.Settings{Send: true}); err != nil { // the other's change lands
		t.Fatal(err)
	}
	other()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := restream.LoadSettings(dir); !got.Send || !got.AllowPrivate {
		t.Fatalf("one change was lost: %+v", got)
	}
}

// What the service's restream obeys: a stop latched on disk before the start holds from the first moment, and every
// stop and resume (Pause everything here) is said to it at once.
func TestStopHeldFollowsTheLatchFromTheStart(t *testing.T) {
	paths := config.HomePaths(t.TempDir())
	if err := safety.WriteLocalFile(paths.LatchFile(), true); err != nil { // `openvibe-link stop`, then a reboot
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Plugins = nil
	cfg.Video.Source = "off"
	n, err := New(Options{Config: cfg, Paths: paths, Creds: &credentials.Credentials{}, Version: "test", NoShares: true,
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if !n.StopHeld() {
		t.Fatal("a node that starts with the stop latched is not held")
	}
	said := make(chan bool, 4)
	n.OnStopChange(func(held bool) { said <- held })
	if err := n.panelPause(false); err != nil {
		t.Fatal(err)
	}
	if held := <-said; held || n.StopHeld() {
		t.Fatal("the resume was not said as released")
	}
	if err := n.panelPause(true); err != nil {
		t.Fatal(err)
	}
	if held := <-said; !held || !n.StopHeld() {
		t.Fatal("Pause everything was not said as held")
	}
}
