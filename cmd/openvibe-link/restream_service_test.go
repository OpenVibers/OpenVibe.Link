package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/restream"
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
	go func() { defer close(done); restreamService(ctx, dir, log, run) }()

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
