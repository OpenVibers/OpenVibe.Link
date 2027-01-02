package restream

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The upload test counts what arrived against the time until the answer. The fake reads 64 KB every 20 ms (at most
// about 26 Mbit/s), so the result is what the fake took, not what the sender wrote into a buffer.
func TestTheUploadTestMeasuresWhatArrived(t *testing.T) {
	var got atomic.Int64
	var auth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization") + r.Header.Get("Cookie"))
		buf := make([]byte, 64<<10)
		for {
			n, err := io.ReadFull(r.Body, buf)
			got.Add(int64(n))
			if err != nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	start := time.Now()
	u, err := MeasureUpload(context.Background(), srv.Client(), srv.URL, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if u.Kbps < 3000 || u.Kbps > 28000 {
		t.Fatalf("upload: %d kbit/s, the fake takes at most about 26000", u.Kbps)
	}
	if took := time.Since(start); took < time.Second || took > 10*time.Second {
		t.Fatalf("the test took %s for a 1 s test", took)
	}
	if got.Load() == 0 || auth.Load() != "" {
		t.Fatalf("the fake got %d bytes and a credential %q", got.Load(), auth.Load())
	}

	missing := httptest.NewServer(http.NotFoundHandler())
	defer missing.Close()
	if _, err := MeasureUpload(context.Background(), missing.Client(), missing.URL, 100*time.Millisecond); err == nil ||
		err.Error() != "OpenVibe did not take the upload test (HTTP 404)" {
		t.Fatalf("a server without the test: %v", err)
	}
}

// A server that answers 2xx before it took the bytes (a proxy, a login page, a route that reads nothing) measured
// nothing: what sat in the buffers never arrived. It must not be kept as an upload of many Gbit/s.
func TestAnAnswerBeforeTheBytesArrivedMeasuresNothing(t *testing.T) {
	for name, read := range map[string]int64{"reads nothing": 0, "reads 256 KB": 256 << 10} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.CopyN(io.Discard, r.Body, read)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>welcome</html>"))
		}))
		u, err := MeasureUpload(context.Background(), srv.Client(), srv.URL, time.Second)
		srv.Close()
		if err == nil || err.Error() != "OpenVibe answered before the upload test was done: nothing was measured" || u.Kbps != 0 {
			t.Fatalf("%s: kept %d kbit/s, err %v", name, u.Kbps, err)
		}
	}
}

// A server that answers 2xx at once and reads the bytes only while its answer's body comes (review of 13f68d97):
// the transport sent the rest of the test while MeasureUpload read that body, so the test looked done. What went
// before the answer is what counts, and it was not done then: nothing is kept.
func TestAnEarlyAnswerWithASlowBodyMeasuresNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		if err := rc.EnableFullDuplex(); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusOK)
		if err := rc.Flush(); err != nil {
			t.Error(err)
		}
		_, _ = io.Copy(io.Discard, r.Body) // the whole test arrives after the answer
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	u, err := MeasureUpload(context.Background(), srv.Client(), srv.URL, 300*time.Millisecond)
	if err == nil || err.Error() != "OpenVibe answered before the upload test was done: nothing was measured" || u.Kbps != 0 {
		t.Fatalf("kept %d kbit/s, err %v", u.Kbps, err)
	}
}

func TestAboutNPlacesAndTheWarningBeforeStart(t *testing.T) {
	if n := Fits(20000, 6000); n != 2 {
		t.Fatalf("20 Mbit/s at 6 Mbit/s keeps a fifth free: %d", n)
	}
	u := Upload{Kbps: 20000}
	if w := Warning(2, u, 6000); w != "" {
		t.Fatalf("two fit: %q", w)
	}
	if w := Warning(5, u, 6000); w != "5 places are on, and your upload carries about 2 at 6 Mbit/s. Turn some off before you start, or the last ones will stutter." {
		t.Fatalf("too many: %q", w)
	}
	if w := Warning(1, Upload{Kbps: 4500}, 6000); w != "Your upload of 4.5 Mbit/s is not enough for one place at 6 Mbit/s. Lower your quality before you start." {
		t.Fatalf("none fits: %q", w)
	}
	if w := Warning(9, Upload{}, 6000); w != "" {
		t.Fatalf("without a test nothing is claimed: %q", w)
	}
	if Rate(800) != "800 kbit/s" || Rate(12500) != "12.5 Mbit/s" {
		t.Fatal(Rate(800), Rate(12500))
	}
}

// Link and install.sh say the same one command for each system.
func TestTheInstallCommandIsTheSameInLinkAndInstallSh(t *testing.T) {
	cases := map[string]string{
		"ID=debian\n":                               "sudo apt install ffmpeg",
		"ID=raspbian\nID_LIKE=debian\n":             "sudo apt install ffmpeg",
		"ID=linuxmint\nID_LIKE=\"ubuntu debian\"\n": "sudo apt install ffmpeg",
		"ID=fedora\n":                               "sudo dnf install ffmpeg-free",
		"ID=manjaro\nID_LIKE=arch\n":                "sudo pacman -S ffmpeg",
		"ID=alpine\n":                               "sudo apk add ffmpeg",
		"ID=\"opensuse-tumbleweed\"\nID_LIKE=\"opensuse suse\"\n": "sudo zypper install ffmpeg",
		"ID=rocky\nID_LIKE=\"rhel centos fedora\"\n":              "",
		"ID=nixos\n": "",
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "install", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	fn, ok := ffmpegHintFunc(script)
	if !ok {
		t.Fatal("install.sh has no ffmpeg_hint")
	}
	dir := t.TempDir()
	for rel, want := range cases {
		if got := InstallCommand("linux", []byte(rel)); got != want {
			t.Errorf("Link for %q: %q, want %q", rel, got, want)
		}
		if runtime.GOOS != "linux" {
			continue
		}
		f := filepath.Join(dir, "os-release")
		if err := os.WriteFile(f, []byte(rel), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("sh", "-c", fn+"\nffmpeg_hint \"$1\"", "sh", f).Output()
		if got := strings.TrimSpace(string(out)); err != nil || got != want {
			t.Errorf("install.sh for %q: %q (%v), want %q", rel, got, err, want)
		}
	}
	if InstallCommand("darwin", nil) != "brew install ffmpeg" || InstallCommand("windows", nil) != "winget install --id Gyan.FFmpeg -e" {
		t.Fatal("macOS and Windows")
	}
}

// ffmpegHintFunc cuts the ffmpeg_hint function out of install.sh. A Windows checkout turns the file's line ends
// into CRLF, so they are made plain first; otherwise the function's closing "\n}\n" is never found there.
func ffmpegHintFunc(script []byte) (string, bool) {
	body := strings.ReplaceAll(string(script), "\r\n", "\n")
	i := strings.Index(body, "\nffmpeg_hint() {")
	if i < 0 {
		return "", false
	}
	j := strings.Index(body[i+1:], "\n}\n")
	if j < 0 {
		return "", false
	}
	return body[i+1 : i+1+j+2], true
}

// The same install.sh checked out with CRLF line ends (as on Windows) still yields the whole function.
func TestFfmpegHintIsFoundWhateverTheLineEnds(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "install", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	lf := strings.ReplaceAll(string(script), "\r\n", "\n")
	crlf := strings.ReplaceAll(lf, "\n", "\r\n")
	a, okLF := ffmpegHintFunc([]byte(lf))
	b, okCRLF := ffmpegHintFunc([]byte(crlf))
	if !okLF || !okCRLF {
		t.Fatalf("found with LF %v, with CRLF %v", okLF, okCRLF)
	}
	if a != b || !strings.HasPrefix(a, "ffmpeg_hint() {\n") || !strings.HasSuffix(a, "\n}") || strings.Contains(a, "\r") {
		t.Fatalf("LF and CRLF give different functions:\n%q\n%q", a, b)
	}
}

func TestSettingsAreOffByDefaultAndSnapshotsGoStale(t *testing.T) {
	dir := t.TempDir()
	if s := LoadSettings(dir); s.AllowPrivate || s.Upload != nil {
		t.Fatalf("no file: %+v", s)
	}
	if err := os.WriteFile(filepath.Join(dir, settingsFile), []byte(`{"allow_private":tru`), 0o600); err != nil {
		t.Fatal(err)
	}
	if LoadSettings(dir).AllowPrivate {
		t.Fatal("a broken file allows nothing")
	}
	if err := SaveSettings(dir, Settings{AllowPrivate: true, Upload: &Upload{Kbps: 9000}}); err != nil {
		t.Fatal(err)
	}
	if s := LoadSettings(dir); !s.AllowPrivate || s.Upload.Kbps != 9000 {
		t.Fatalf("saved: %+v", s)
	}
	if st, _ := os.Stat(filepath.Join(dir, settingsFile)); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("restream.json is %v", st.Mode().Perm())
	}
	now := time.Now()
	if err := WriteSnapshot(dir, Snapshot{Source: SourceOpenVibe, At: now}); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadSnapshot(dir, now.Add(5*time.Second)); !ok {
		t.Fatal("a fresh snapshot")
	}
	if _, ok := ReadSnapshot(dir, now.Add(20*time.Second)); ok {
		t.Fatal("an old snapshot means nothing sends")
	}
	var m Meter
	m.Kbps(0, now)
	if k := m.Kbps(750_000, now.Add(2*time.Second)); k != 3000 {
		t.Fatalf("750 kB in 2 s: %d kbit/s", k)
	}
	if k := m.Kbps(760_000, now.Add(2500*time.Millisecond)); k != 3000 {
		t.Fatalf("under a second keeps the last rate: %d", k)
	}
}
