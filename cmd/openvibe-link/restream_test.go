package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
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
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
)

func TestRestreamKeepsAPlacesKeyOnlyHereReadFromStdin(t *testing.T) {
	dir := t.TempDir()
	const key = "live_fake_0123456789abcdef"
	run := func(stdin string, args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := runWithStdin(append(append([]string{"restream"}, args...), "--home", dir), strings.NewReader(stdin), &out, &errb)
		if strings.Contains(out.String()+errb.String(), key) {
			t.Fatalf("restream %v printed the key:\n%s%s", args, out.String(), errb.String())
		}
		return code, out.String(), errb.String()
	}
	if code, _, _ := run("", "add", "Home Kick", "--platform", "kick", "--server", "rtmps://ingest.example/app", "--key", key); code != 2 {
		t.Fatalf("a key on the command line is refused: %d", code)
	}
	if code, _, errs := run("\n", "add", "Home Kick", "--platform", "kick", "--server", "rtmps://ingest.example/app"); code != 1 || !strings.Contains(errs, "no key on stdin") {
		t.Fatalf("no key on stdin: %d %s", code, errs)
	}
	if code, _, errs := run(key+"\n", "add", "Home Kick", "--server", "rtmps://"+key+"@ingest.example/app"); code != 1 || !strings.Contains(errs, "without the key") {
		t.Fatalf("a key in the address is refused: %d %s", code, errs)
	}
	code, out, errs := run(key+"\n", "add", "Home Kick", "--platform", "kick", "--server", "rtmps://ingest.example/app", "--need", "medium")
	if code != 0 || !strings.Contains(out, "kept only on this machine") {
		t.Fatalf("add: %d %s %s", code, out, errs)
	}
	path := filepath.Join(dir, restreamFile)
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), `"key": "`+key+`"`) {
		t.Fatalf("the key is kept in Link's own store: %v %s", err, raw)
	}
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("the store is 0600, like the Link's other secrets: %o", st.Mode().Perm())
	}
	if code, out, _ = run("", "list"); code != 0 || !strings.Contains(out, "Home Kick") || !strings.Contains(out, "on ") || !strings.Contains(out, "medium") {
		t.Fatalf("list: %d %s", code, out)
	}
	if code, out, _ = run("", "off", "Home Kick"); code != 0 || !strings.Contains(out, "off") {
		t.Fatalf("off: %d %s", code, out)
	}
	if code, out, _ = run("", "list", "--json"); code != 0 || !strings.Contains(out, `"on":false`) || !strings.Contains(out, `"key":"kept here"`) {
		t.Fatalf("list --json after off: %d %s", code, out)
	}
	if code, _, _ = run("", "on", "Nowhere"); code != 1 {
		t.Fatalf("on for a place that is not here: %d", code)
	}
	if code, out, _ = run("", "status"); code != 0 || out != "Off. Turn it on with: openvibe-link restream on\n" {
		t.Fatalf("status without start: %d %s", code, out)
	}
	b, _ := json.Marshal(map[string]any{"updated_at": time.Now().UTC(), "server": "https://openre.stream",
		"outputs": []map[string]any{{"output_id": "out_1", "name": "Twitch", "state": "retrying", "attempts": 2, "last_error": "the place refused the key"},
			{"output_id": "out_2", "name": "Sam's Kick", "for": "sam", "state": "live"}}})
	_ = os.WriteFile(filepath.Join(dir, restreamStatusFile), b, 0o600)
	if code, out, _ = run("", "status"); code != 0 || !strings.Contains(out, "Twitch") || !strings.Contains(out, "attempt 2: the place refused the key") ||
		!strings.Contains(out, "live      for sam") {
		t.Fatalf("status while start runs: %d %s", code, out)
	}
}

func TestRestreamStartSaysTheUploadFirstAndWritesThePanelsSnapshot(t *testing.T) {
	dir := t.TempDir()
	if err := restream.SaveSettings(dir, restream.Settings{AllowPrivate: true, Upload: &restream.Upload{Kbps: 10000, At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	set := restream.LoadSettings(dir)
	report := restreamReporter(dir, "https://openre.stream", set, &out)
	if !set.AllowPrivate || !strings.Contains(out.String(), "Places inside your network are allowed") ||
		!strings.Contains(out.String(), "Your upload test said 10 Mbit/s: about 1 place at 6 Mbit/s.") {
		t.Fatalf("before anything is sent: %q", out.String())
	}
	out.Reset()
	outs := []restream.OutputState{{OutputID: "o3", Name: "YouTube", State: "starting"}, {OutputID: "o1", Name: "Kick", State: "live", Kbps: 5900},
		{OutputID: "o2", Name: "Twitch", State: "retrying", Attempts: 2, LastError: "the place refused the key"}, {OutputID: "o4", Name: "Old", State: "failed"}}
	s := restream.New(restream.Options{})
	report(outs, s)
	report(outs, s)
	if got := out.String(); strings.Count(got, "3 places are on, and your upload carries about 1 at 6 Mbit/s") != 1 {
		t.Fatalf("the warning, once for three places meant to send: %q", got)
	}
	snap, ok := restream.ReadSnapshot(dir, time.Now())
	if !ok || snap.Source != restream.SourceOpenVibe || snap.Keys != restream.KeysSealed || len(snap.Places) != 4 ||
		snap.Places[0].Place != "Kick" || snap.Places[2].LastError != "the place refused the key" {
		t.Fatalf("the panel's snapshot: %+v %v", snap, ok)
	}
	var st struct{ Server string }
	if b, err := os.ReadFile(filepath.Join(dir, restreamStatusFile)); err != nil || json.Unmarshal(b, &st) != nil || st.Server != "https://openre.stream" {
		t.Fatalf("restream status's file: %v %s", err, b)
	}
	restream.ClearSnapshot(dir)
	if _, ok := restream.ReadSnapshot(dir, time.Now()); ok {
		t.Fatal("a restream that ended still shows in the panel")
	}
}

func TestRestreamCommandsAtOnceNeverLoseAChange(t *testing.T) {
	paths := config.DefaultPaths(t.TempDir())
	const n = 16
	if err := restreamAdd(paths, "Watched", "kick", "rtmps://ingest.example/app", "", strings.NewReader("fake-watched-key\n"), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, n+1)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- restreamAdd(paths, fmt.Sprintf("Place %d", i), "kick", "rtmps://ingest.example/app", "", strings.NewReader("fake-key\n"), io.Discard, io.Discard)
		}()
	}
	wg.Add(1)
	go func() { defer wg.Done(); errs <- restreamSwitch(paths, "Watched", false, io.Discard) }() // off, beside the adds
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	places, err := loadRestreamPlaces(paths.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(places) != n+1 {
		t.Fatalf("%d adds at once beside an off kept %d places, want %d", n, len(places), n+1)
	}
	for _, p := range places {
		if p.Name == "Watched" && p.On {
			t.Fatal("an off made beside the adds was lost: the place would still be sent to")
		}
	}
	if _, err := os.Stat(filepath.Join(paths.ConfigDir, restreamFile+".lock")); !os.IsNotExist(err) {
		t.Fatalf("the lock is left behind: %v", err)
	}
}

// Windows CI went red on TestRestreamCommandsAtOnceNeverLoseAChange with "restream-places.json.lock: Access is
// denied": a lock just removed while a waiting command's Stat still had it open stays delete pending, and creating it
// again is refused as access denied. That is the lock being let go, so the command waits for it, as for one that exists.
func TestARestreamLockBeingLetGoOnWindowsIsWaitedFor(t *testing.T) {
	lock := filepath.Join(t.TempDir(), restreamFile+".lock")
	pending := &fs.PathError{Op: "open", Path: lock, Err: fs.ErrPermission} // what CreateFile gives a delete-pending file
	refusals := 3
	open := func(name string) (*os.File, error) {
		if refusals > 0 {
			refusals--
			return nil, pending
		}
		return openRestreamLock(name)
	}
	if err := takeRestreamLock(lock, "windows", open, 10*time.Second); err != nil {
		t.Fatalf("a lock being let go on Windows ended the command: %v", err)
	}
	if refusals != 0 {
		t.Fatalf("the lock was taken with %d refusals left", refusals)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("the lock was not made once it was let go: %v", err)
	}

	// A refusal that never ends is a folder this user may not write: it is said as it is, not as a busy lock.
	always := func(string) (*os.File, error) { return nil, pending }
	if err := takeRestreamLock(lock+"2", "windows", always, 0); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("a folder that cannot be written on Windows: %v", err)
	}
	// Elsewhere access denied never means a lock being let go, so it is returned at once.
	calls := 0
	counted := func(string) (*os.File, error) { calls++; return nil, pending }
	if err := takeRestreamLock(lock+"3", "linux", counted, 10*time.Second); !errors.Is(err, fs.ErrPermission) || calls != 1 {
		t.Fatalf("access denied off Windows: %v after %d tries", err, calls)
	}
	// A lock another command holds is still waited for and then named as such.
	if err := takeRestreamLock(lock, runtime.GOOS, openRestreamLock, 0); err == nil || !strings.Contains(err.Error(), "another restream command") {
		t.Fatalf("a held lock: %v", err)
	}
}

// Two `restream start` on one machine ended each other's run at OpenRestream over and over (one sign-in for each
// Link): the second is refused while the first runs, and once it has ended a start goes ahead.
func TestASecondRestreamStartIsRefusedWhileOneRuns(t *testing.T) {
	home := t.TempDir()
	paths := config.DefaultPaths(home)
	running, err := lockRestreamStart(paths.StateDir, restreamByHand) // what the first start holds while it runs
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := cmdRestream([]string{"start", "--home", home}, strings.NewReader(""), io.Discard, &stderr); code == 0 ||
		!strings.Contains(stderr.String(), "restream start is already running on this machine") {
		t.Fatalf("a second start beside a running one: %d %q", code, stderr.String())
	}
	running()
	stderr.Reset()
	if cmdRestream([]string{"start", "--home", home}, strings.NewReader(""), io.Discard, &stderr); strings.Contains(stderr.String(), "already running") {
		t.Fatalf("a start after the first ended: %q", stderr.String())
	}
}

// `restream test` is the panel's upload test from the terminal, run only when typed: it keeps its result where the
// panel keeps it, and the service's heartbeat says it to OpenRestream as `fits`. `restream on` says it exists.
func TestRestreamTestRunsTheUploadTestWhenTyped(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer srv.Close()
	old := restreamUploadTestURL
	restreamUploadTestURL = srv.URL
	defer func() { restreamUploadTestURL = old }()
	home := t.TempDir()
	paths := config.DefaultPaths(home)
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := cmdRestream(append(args, "--home", home), strings.NewReader(""), &out, &errb)
		return code, out.String(), errb.String()
	}
	if code, out, _ := run("on"); code != 0 || !strings.Contains(out, "How many places this machine carries: run the upload test in Link's panel, or: openvibe-link restream test\n") {
		t.Fatalf("restream on says the test exists: %d %q", code, out)
	}
	if n, ok := restreamFits(paths.StateDir); ok || n != 0 || hits.Load() != 0 {
		t.Fatalf("no test before it is typed: fits %d %v, %d requests", n, ok, hits.Load())
	}
	// While places are sent to, the test would take their upload: refused, nothing sent.
	if err := restream.WriteSnapshot(paths.StateDir, restream.Snapshot{Places: []restream.State{{Place: "Twitch", State: "live"}}, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := run("test"); code != 1 || !strings.Contains(errs, "stop sending first") || hits.Load() != 0 {
		t.Fatalf("while a place is sent to: %d %q, %d requests", code, errs, hits.Load())
	}
	restream.ClearSnapshot(paths.StateDir)
	code, out, errs := run("test")
	u := restream.LoadSettings(paths.StateDir)
	if code != 0 || hits.Load() != 1 || u.Upload == nil || u.Upload.Kbps <= 0 || !u.Send ||
		!strings.Contains(out, "Your upload: "+restream.Rate(u.Upload.Kbps)+". It carries about") || !strings.HasSuffix(out, "OpenRestream is told with the next heartbeat.\n") {
		t.Fatalf("restream test: %d %q %q, kept %+v", code, out, errs, u)
	}
	if n, ok := restreamFits(paths.StateDir); !ok || n != restream.Fits(u.Upload.Kbps, restream.DefaultQualityKbps) {
		t.Fatalf("the heartbeat's fits: %d %v", n, ok)
	}
	// Paused: nothing runs until resume.
	latch, _ := safety.OpenLatch(paths.LatchFile())
	if _, err := latch.SetLocal(); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := run("test"); code != 1 || !strings.Contains(errs, "Link is paused") || hits.Load() != 1 {
		t.Fatalf("while paused: %d %q", code, errs)
	}
}
