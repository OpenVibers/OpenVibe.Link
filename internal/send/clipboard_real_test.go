package send

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The macOS and Windows change-count commands against the computer's real clipboard: the count must move on a write and
// stay put without one (a command that printed a new number on every call would make every write look landed), and the
// window's check must say yes to a real write and no to a write that never came. It writes the clipboard, so it runs
// only when asked: CI sets OPENVIBE_REAL_CLIPBOARD=1 on its macOS and Windows runners, where a missing count fails.
func TestRealClipboardChangeCount(t *testing.T) {
	if os.Getenv("OPENVIBE_REAL_CLIPBOARD") != "1" {
		t.Skip("writes this computer's clipboard; set OPENVIBE_REAL_CLIPBOARD=1 to run it")
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("only macOS and Windows keep a clipboard change count")
	}
	ctx := context.Background()
	clip := SystemClipboard()
	if old, err := clip.Read(ctx); err == nil {
		t.Cleanup(func() { _ = clip.Write(ctx, old) })
	}
	text := fmt.Sprintf("OpenVibe.Link clipboard check %d", time.Now().UnixNano())

	started := time.Now()
	before, err := ReadChangeCount(ctx, clip)
	if err != nil {
		t.Fatalf("the change count could not be read: %v", err)
	}
	t.Logf("change count %d, read in %s", before, time.Since(started).Round(time.Millisecond))
	if err := clip.Write(ctx, text); err != nil {
		t.Fatal(err)
	}
	after, err := ReadChangeCount(ctx, clip)
	if err != nil || after == before {
		t.Fatalf("after a write the count is %d (was %d): %v", after, before, err)
	}
	if again, err := ReadChangeCount(ctx, clip); err != nil || again != after {
		t.Fatalf("the count moved from %d to %d without a write: %v", after, again, err)
	}
	if got, err := clip.Read(ctx); err != nil || strings.TrimRight(got, "\r\n") != text {
		t.Fatalf("read back %q: %v", got, err)
	}

	service := NewService(ServiceOptions{Clipboard: clip})
	hold, err := service.HoldClipboard()
	if err != nil {
		t.Fatal(err)
	}
	if err := service.MarkClipboard(ctx, hold); err != nil {
		t.Fatal(err)
	}
	if ok, err := service.ClipboardLanded(ctx, hold, text); ok || err != nil {
		t.Fatalf("no write, and the check said %v: %v", ok, err)
	}
	if err := service.MarkClipboard(ctx, hold); err != nil {
		t.Fatal(err)
	}
	if err := clip.Write(ctx, text+" again"); err != nil {
		t.Fatal(err)
	}
	if ok, err := service.ClipboardLanded(ctx, hold, text+" again"); !ok || err != nil {
		t.Fatalf("a real write, and the check said %v: %v", ok, err)
	}
}
