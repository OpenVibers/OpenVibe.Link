package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/restream"
	"github.com/OpenVibers/OpenVibe.Link/internal/service"
)

// shortRestreamTimes makes the service's waits short for a test (the loop itself is unchanged).
func shortRestreamTimes(t *testing.T) {
	old := []time.Duration{restreamPoll, restreamRetry, restreamFirstPause, restreamMaxPause, restreamSteady}
	restreamPoll, restreamRetry, restreamFirstPause, restreamMaxPause, restreamSteady =
		5*time.Millisecond, 60*time.Millisecond, 20*time.Millisecond, 80*time.Millisecond, time.Hour
	t.Cleanup(func() {
		restreamPoll, restreamRetry, restreamFirstPause, restreamMaxPause, restreamSteady = old[0], old[1], old[2], old[3], old[4]
	})
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func setSend(t *testing.T, dir string, on bool) {
	t.Helper()
	set := restream.LoadSettings(dir)
	set.Send = on
	if err := restream.SaveSettings(dir, set); err != nil {
		t.Fatal(err)
	}
}

// Off, nothing runs. On, the own worker runs in the service; a crash starts it again after a pause that grows; a
// missing ffmpeg is said once (with the one command) and tried again at its own pace; off ends the run it holds.
func TestTheServiceSendsWhileTheSwitchIsOnAndStartsAgainByItself(t *testing.T) {
	shortRestreamTimes(t)
	dir := t.TempDir()
	var logs syncBuf
	log := slog.New(slog.NewTextHandler(&logs, nil))
	var mu sync.Mutex
	var starts []time.Time
	handedBack := make(chan struct{})
	run := func(ctx context.Context) error {
		mu.Lock()
		starts = append(starts, time.Now())
		n := len(starts)
		mu.Unlock()
		switch {
		case n <= 3:
			return errors.New("OpenRestream refused this machine (HTTP 500)") // a crash
		case n <= 5:
			return errNoFFmpeg
		}
		<-ctx.Done() // runs until the switch goes off: RunOwn hands every output back here
		close(handedBack)
		return nil
	}
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(starts) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		restreamService(ctx, dir, log, restreamStop{held: func() bool { return false }}, run)
	}()

	time.Sleep(50 * time.Millisecond) // the default is off
	if n := count(); n != 0 {
		t.Fatalf("the own worker ran %d times with the switch off", n)
	}
	setSend(t, dir, true)
	for end := time.Now().Add(10 * time.Second); count() < 6; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the service started the worker %d times, want 6", count())
		}
	}
	mu.Lock()
	for i, least := range []time.Duration{20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond, restreamRetry} {
		if gap := starts[i+1].Sub(starts[i]); gap < least {
			t.Errorf("start %d came %s after the one before, want at least %s", i+2, gap, least)
		}
	}
	mu.Unlock()
	if got := strings.Count(logs.String(), "restream waits for ffmpeg"); got != 1 || !strings.Contains(logs.String(), ffmpegInstall()) {
		t.Fatalf("a missing ffmpeg is said once with the command that installs it, said %d times:\n%s", got, logs.String())
	}
	setSend(t, dir, false)
	select {
	case <-handedBack:
	case <-time.After(10 * time.Second):
		t.Fatal("turning the switch off did not end the run")
	}
	time.Sleep(50 * time.Millisecond)
	if n := count(); n != 6 {
		t.Fatalf("the worker started again with the switch off: %d starts", n)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the service's restream did not end with the service")
	}
}

// One lock for both: `restream start` by hand says the service sends and ends.
func TestRestreamStartSaysTheServiceSendsAndEnds(t *testing.T) {
	home := t.TempDir()
	held, err := lockRestreamStart(config.DefaultPaths(home).StateDir, restreamByService)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	var stderr bytes.Buffer
	if code := cmdRestream([]string{"start", "--home", home}, strings.NewReader(""), io.Discard, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "Link's service already sends your streams from this machine") {
		t.Fatalf("start while the service sends: %d %q", code, stderr.String())
	}
}

// `restream on|off` without a name is the machine's switch, kept in restream.json beside the panel's.
func TestRestreamOnAndOffSetTheMachinesSwitch(t *testing.T) {
	home := t.TempDir()
	if err := restream.SaveSettings(home, restream.Settings{AllowPrivate: true}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := cmdRestream([]string{"on", "--home", home}, strings.NewReader(""), &out, io.Discard); code != 0 ||
		!strings.Contains(out.String(), "Sending from this machine is on") || !restream.LoadSettings(home).Send {
		t.Fatalf("on: %d %q %+v", code, out.String(), restream.LoadSettings(home))
	}
	if !restream.LoadSettings(home).AllowPrivate {
		t.Fatal("turning it on lost the panel's other switch")
	}
	out.Reset()
	if code := cmdRestream([]string{"off", "--home", home}, strings.NewReader(""), &out, io.Discard); code != 0 ||
		!strings.Contains(out.String(), "hands every place back") || restream.LoadSettings(home).Send {
		t.Fatalf("off: %d %q", code, out.String())
	}
}

// within waits for a signal on ch, failing the test when none comes.
func within(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal(what)
	}
}

// The kill switch holds restream too (review of 9d4d7a50): a stop latched before the restart means nothing is sent
// from the first moment; a stop while sending ends the run (every place handed back); only the resume sends again.
func TestTheServiceSendsNothingWhileAStopIsLatched(t *testing.T) {
	shortRestreamTimes(t)
	dir := t.TempDir()
	setSend(t, dir, true)
	var stopped atomic.Bool
	stopped.Store(true) // latched on disk before the restart: the node starts stopped
	looked := make(chan struct{}, 64)
	changed := make(chan struct{}, 1)
	stop := restreamStop{held: func() bool {
		select {
		case looked <- struct{}{}:
		default:
		}
		return stopped.Load()
	}, changed: changed}
	latch := func(on bool) {
		stopped.Store(on)
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	var runs atomic.Int32
	started, ended := make(chan struct{}, 4), make(chan struct{}, 4)
	run := func(ctx context.Context) error {
		runs.Add(1)
		started <- struct{}{}
		<-ctx.Done() // RunOwn hands every output back here
		ended <- struct{}{}
		return nil
	}
	lookedAgain := func(what string) {
		for len(looked) > 0 {
			<-looked
		}
		for i := 0; i < 3; i++ {
			within(t, looked, what)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); restreamService(ctx, dir, slog.New(slog.DiscardHandler), stop, run) }()

	lookedAgain("the service never looked at the latch")
	if n := runs.Load(); n != 0 {
		t.Fatalf("the switch is on but a stop is latched: the own worker ran %d times", n)
	}
	latch(false) // resume
	within(t, started, "the resume did not send again")
	latch(true) // openvibe-link stop, or Pause everything, while live
	within(t, ended, "a stop while sending did not end the run")
	lookedAgain("the service stopped looking at the latch")
	if n := runs.Load(); n != 1 {
		t.Fatalf("the own worker started again while stopped: %d runs", n)
	}
	latch(false)
	within(t, started, "the second resume did not send again")
	cancel()
	within(t, done, "the service's restream did not end with the service")
}

// The panel's change of restream.json (the upload test, the address switch) beside `restream on` in another process
// lost one of them (review of 9d4d7a50): the switch now waits for the same lock.
func TestRestreamOnBesideThePanelsChangeKeepsBoth(t *testing.T) {
	paths := config.DefaultPaths(t.TempDir())
	waiting := make(chan struct{}, 1)
	restream.LockWaits = func(path string) {
		if filepath.Base(path) == restream.SettingsLock {
			waiting <- struct{}{}
		}
	}
	t.Cleanup(func() { restream.LockWaits = nil })
	switched := make(chan error, 1)
	err := restream.ChangeSettings(paths.StateDir, func(s *restream.Settings) { // the panel, between its read and write
		go func() { switched <- restreamSendHere(paths, true, false, io.Discard) }()
		select {
		case <-waiting:
		case err := <-switched: // written in the middle of the panel's change: the panel's write below loses it
			switched <- err
		}
		s.AllowPrivate = true
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-switched; err != nil {
		t.Fatal(err)
	}
	if got := restream.LoadSettings(paths.StateDir); !got.Send || !got.AllowPrivate {
		t.Fatalf("one change was lost: %+v", got)
	}
}

// A start by hand at the moment the service has taken the lock, before it wrote who holds it, said the start by hand
// ran (review of 9d4d7a50): who is now written before anyone can find the lock taken.
func TestAStartAsTheServiceTakesTheLockSaysTheServiceSends(t *testing.T) {
	dir := t.TempDir()
	waiting := make(chan struct{}, 1)
	restream.LockWaits = func(path string) {
		if filepath.Base(path) == restreamWhoLock {
			waiting <- struct{}{}
		}
	}
	answer := make(chan error, 1)
	restreamLockTaken = func() { // the service holds the lock; who is not written yet
		go func() { _, err := lockRestreamStart(dir, restreamByHand); answer <- err }()
		select {
		case <-waiting:
		case err := <-answer:
			answer <- err
		}
	}
	t.Cleanup(func() { restream.LockWaits, restreamLockTaken = nil, nil })
	held, err := lockRestreamStart(dir, restreamByService)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	if err := <-answer; !errors.Is(err, errRestreamService) {
		t.Fatalf("a start by hand beside the service: %v, want %v", err, errRestreamService)
	}
}

// `restream status` while the switch is on and the service does not send said "not running, start it" (tried on a
// fresh Ubuntu 24.04): it now says on, what the service waits for and the one thing to do, and off once it is off.
func TestRestreamStatusSaysWhatTheServiceWaitsFor(t *testing.T) {
	shortRestreamTimes(t)
	home := t.TempDir()
	dir := config.DefaultPaths(home).StateDir
	status := func() string {
		t.Helper()
		var out bytes.Buffer
		if code := cmdRestream([]string{"status", "--home", home}, strings.NewReader(""), &out, io.Discard); code != 0 {
			t.Fatalf("status: %d %q", code, out.String())
		}
		return strings.TrimSpace(out.String())
	}
	if got := status(); got != "Off. Turn it on with: openvibe-link restream on" {
		t.Fatalf("off: %q", got)
	}
	setSend(t, dir, true)
	if got := status(); got != "On. It is starting." {
		t.Fatalf("on, before the service said anything: %q", got)
	}
	var why atomic.Value
	why.Store(errNoFFmpeg)
	var stopped atomic.Bool
	run := func(ctx context.Context) error { return why.Load().(error) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		restreamService(ctx, dir, slog.New(slog.DiscardHandler), restreamStop{held: stopped.Load}, run)
	}()
	defer func() { cancel(); <-done }()
	says := func(want string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			got := status()
			if got == want {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("status says %q, want %q", got, want)
			}
		}
	}
	ff := "get it from https://ffmpeg.org/download.html"
	if c := restream.FindFFmpeg().Install; c != "" {
		ff = c
	}
	says("On. It waits for ffmpeg: " + ff + ". Link tries again every minute.")
	why.Store(errNotAdded)
	says("On. It waits for this machine to be added to OpenVibe: add it on openvibe.bot/machines. Link tries again every minute.")
	why.Store(errRestreamRunning)
	says("On. It waits: `openvibe-link restream start` runs by hand here. Link's service sends once that ends.")
	var out bytes.Buffer
	if code := cmdRestream([]string{"status", "--json", "--home", home}, strings.NewReader(""), &out, io.Discard); code != 0 ||
		!strings.Contains(out.String(), `"on":true`) || !strings.Contains(out.String(), `"waits":"by-hand"`) || !strings.Contains(out.String(), `"running":false`) {
		t.Fatalf("status --json: %d %s", code, out.String())
	}
	stopped.Store(true)
	says("On. It waits: everything is stopped on this machine. It sends again after: openvibe-link resume")
	setSend(t, dir, false)
	says("Off. Turn it on with: openvibe-link restream on")
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, ok := restream.ReadWait(dir); !ok {
			break
		}
		if time.Now().After(end) {
			t.Fatal("off, the service still says it waits")
		}
	}
}

// Without sudo the service's state folder (0700, its own account) cannot be read: status said "Off. Turn it on" to a
// person whose switch was on (and --json "on":false). It now says it could not read the switch, and how to.
func TestRestreamStatusThatCannotReadTheSwitchDoesNotSayOff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no folder there is closed by its mode, and there is no sudo to run with")
	}
	home := t.TempDir()
	dir := config.HomePaths(home).StateDir
	setSend(t, dir, true)
	if os.Geteuid() == 0 { // root reads any folder: a switch file that cannot be opened stands in for it
		name := filepath.Join(dir, "restream.json")
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(name, name); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	}
	for _, args := range [][]string{{"status", "--home", home}, {"status", "--json", "--home", home}} {
		var out, errb bytes.Buffer
		code := cmdRestream(args, strings.NewReader(""), &out, &errb)
		if code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "could not read the switch") || !strings.Contains(errb.String(), "run with sudo") {
			t.Fatalf("%v: %d out %q err %q", args, code, out.String(), errb.String())
		}
	}
}

// A service that was killed, or stopped while systemd waited to start it again, leaves its last wait behind:
// status said "It waits for ffmpeg … Link tries again every minute" with nothing trying. The service not running
// comes first.
func TestRestreamStatusSaysTheServiceIsNotRunningOverTheWaitItLeft(t *testing.T) {
	dir := t.TempDir()
	paths := config.HomePaths(dir)
	setSend(t, dir, true)
	if err := restream.WriteWait(dir, restream.Wait{For: restream.WaitFFmpeg, Do: "sudo apt install ffmpeg", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	old := serviceStatus
	state := "stopped"
	serviceStatus = func(service.Options) string { return state }
	t.Cleanup(func() { serviceStatus = old })
	status := func(asJSON bool) string {
		t.Helper()
		var out bytes.Buffer
		if err := restreamStatus(paths, asJSON, true, &out); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.String())
	}
	if got := status(false); got != "On. It waits for Link's service, which is not running here: sudo openvibe-link install" {
		t.Fatalf("service stopped, a wait left behind: %q", got)
	}
	if got := status(true); !strings.Contains(got, `"waits":"service"`) || !strings.Contains(got, `"do":"sudo openvibe-link install"`) {
		t.Fatalf("service stopped, --json: %s", got)
	}
	state = "running"
	if got := status(false); got != "On. It waits for ffmpeg: sudo apt install ffmpeg. Link tries again every minute." {
		t.Fatalf("service running: %q", got)
	}
	if got := status(true); !strings.Contains(got, `"waits":"ffmpeg"`) {
		t.Fatalf("service running, --json: %s", got)
	}
}
