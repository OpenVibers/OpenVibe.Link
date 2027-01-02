package restream

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultUploadTest is where the person's upload test sends its bytes: OpenRestream, the same host as the restream-own
// protocol (docs/restream.md). It reads what it is sent, answers, and keeps nothing. No credential goes with it.
const DefaultUploadTest = "https://openre.stream/api/v1/own-workers/upload-test"

// UploadTestFor and uploadTestMax bound one test: it sends random bytes for 8 s, and never more than 64 MB.
const (
	UploadTestFor = 8 * time.Second
	uploadTestMax = 64 << 20
)

// DefaultQualityKbps is "your quality" until a stream says its own: 1080p at 30 frames, the most Twitch takes.
const DefaultQualityKbps = 6000

// Upload is the person's last upload test.
type Upload struct {
	Kbps int       `json:"kbps"`
	At   time.Time `json:"at"`
}

// MeasureUpload sends random bytes to url for at most d and counts them against the time until the answer came, so
// bytes still in a buffer when d ends count only once they arrived. Only the person starts it (the panel's button);
// nothing in Link calls it by itself.
func MeasureUpload(ctx context.Context, client *http.Client, url string, d time.Duration) (Upload, error) {
	if client == nil {
		client = &http.Client{Timeout: d + 20*time.Second}
	}
	block := make([]byte, 64<<10)
	_, _ = rand.Read(block)
	body := &timedBody{block: block, d: d, max: uploadTestMax}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return Upload{}, errors.New("the upload test has no valid address")
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := client.Do(req)
	if err != nil {
		return Upload{}, errors.New("the upload test could not reach OpenVibe")
	}
	// What had gone when the answer came, taken before its body is read: the transport may go on sending the test's
	// bytes while that body comes, and those never counted for the answer.
	n, took, done := body.result()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return Upload{}, errors.New("OpenVibe did not take the upload test (HTTP " + strconv.Itoa(resp.StatusCode) + ")")
	}
	if !done {
		// The answer came before the test had sent its bytes (a proxy, a login page, a server that reads nothing): what
		// went into the buffers did not arrive, so it measures nothing and nothing is kept.
		return Upload{}, errors.New("OpenVibe answered before the upload test was done: nothing was measured")
	}
	if n == 0 || took <= 0 {
		return Upload{}, errors.New("the upload test sent nothing")
	}
	return Upload{Kbps: int(float64(n) * 8 / took.Seconds() / 1000), At: time.Now().UTC()}, nil
}

// timedBody hands out block again and again until d has passed since the first read, or max bytes.
type timedBody struct {
	block []byte
	d     time.Duration
	max   int64
	mu    sync.Mutex
	start time.Time
	n     int64
	done  bool // the body ended (d passed or max sent) before the answer
}

func (b *timedBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.start.IsZero() {
		b.start = time.Now()
	}
	if b.n >= b.max || time.Since(b.start) >= b.d {
		b.done = true
		return 0, io.EOF
	}
	k := copy(p, b.block[b.n%int64(len(b.block)):])
	k = int(min(int64(k), b.max-b.n))
	b.n += int64(k)
	return k, nil
}

func (b *timedBody) result() (int64, time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.start.IsZero() {
		return 0, 0, b.done
	}
	return b.n, time.Since(b.start), b.done
}

// Fits is about how many places an upload carries at a quality, keeping a fifth of it for everything else.
func Fits(uploadKbps, qualityKbps int) int {
	if uploadKbps <= 0 || qualityKbps <= 0 {
		return 0
	}
	return uploadKbps * 4 / 5 / qualityKbps
}

// Warning is what the person reads before starting on places the upload cannot carry, or "" when it can (or when
// there is no test yet: then nothing is claimed).
func Warning(on int, u Upload, qualityKbps int) string {
	if u.Kbps <= 0 || on <= 0 {
		return ""
	}
	fits := Fits(u.Kbps, qualityKbps)
	if fits == 0 {
		return "Your upload of " + Rate(u.Kbps) + " is not enough for one place at " + Rate(qualityKbps) +
			". Lower your quality before you start."
	}
	if on <= fits {
		return ""
	}
	return strconv.Itoa(on) + " places are on, and your upload carries about " + strconv.Itoa(fits) + " at " +
		Rate(qualityKbps) + ". Turn some off before you start, or the last ones will stutter."
}

// Rate says a speed in plain words: 800 kbit/s, 6 Mbit/s, 12.5 Mbit/s.
func Rate(kbps int) string {
	if kbps < 1000 {
		return strconv.Itoa(kbps) + " kbit/s"
	}
	return strconv.FormatFloat(float64(kbps/100)/10, 'f', -1, 64) + " Mbit/s"
}

// FFmpeg is the ffmpeg this machine has, or the one command that installs it here ("" when Link knows none).
type FFmpeg struct {
	Path    string `json:"path,omitempty"`
	Install string `json:"install,omitempty"`
}

// FindFFmpeg uses the ffmpeg on PATH. It installs nothing.
func FindFFmpeg() FFmpeg {
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return FFmpeg{Path: p}
	}
	rel, _ := os.ReadFile("/etc/os-release")
	return FFmpeg{Install: InstallCommand(runtime.GOOS, rel)}
}

// InstallCommand is the one command that installs ffmpeg on this system. install/install.sh's ffmpeg_hint says the
// same (a test holds them together).
func InstallCommand(goos string, osRelease []byte) string {
	switch goos {
	case "darwin":
		return "brew install ffmpeg"
	case "windows":
		return "winget install --id Gyan.FFmpeg -e"
	case "freebsd":
		return "sudo pkg install ffmpeg"
	case "linux":
	default:
		return ""
	}
	var id, like string
	sc := bufio.NewScanner(bytes.NewReader(osRelease))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.TrimSpace(k) {
		case "ID":
			id = v
		case "ID_LIKE":
			like = v
		}
	}
	for _, d := range append([]string{id}, strings.Fields(like)...) {
		switch d {
		case "debian", "ubuntu", "raspbian":
			return "sudo apt install ffmpeg"
		case "fedora":
			return "sudo dnf install ffmpeg-free"
		case "arch":
			return "sudo pacman -S ffmpeg"
		case "alpine":
			return "sudo apk add ffmpeg"
		case "opensuse":
			return "sudo zypper install ffmpeg"
		case "rhel", "centos", "rocky", "almalinux":
			return "" // needs EPEL and RPM Fusion first: not one command
		}
	}
	return ""
}
