package send

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Clipboard is this computer's text clipboard. Link only ever reads and writes text: an image or a file copied
// on one machine stays there.
type Clipboard interface {
	Read(ctx context.Context) (string, error)
	Write(ctx context.Context, text string) error
}

// ChangeCounter is a clipboard that counts its own changes (NSPasteboard's changeCount on macOS, the clipboard sequence
// number on Windows). A write reached the clipboard only when the count moved.
type ChangeCounter interface {
	ChangeCount(ctx context.Context) (uint64, error)
}

// errNoChangeCount says this clipboard has no count, so a caller has to read the text back instead.
var errNoChangeCount = errors.New("this clipboard has no change count")

// ReadChangeCount is the clipboard's change count, or errNoChangeCount when it keeps none.
func ReadChangeCount(ctx context.Context, c Clipboard) (uint64, error) {
	counter, ok := c.(ChangeCounter)
	if !ok || counter == nil {
		return 0, errNoChangeCount
	}
	return counter.ChangeCount(ctx)
}

// commandClipboard uses the clipboard tool the desktop already has, so Link adds no dependency and no C library.
type commandClipboard struct {
	read  [][]string
	write [][]string
	// count prints the clipboard's change count, where the system keeps one. Empty means none.
	count []string
	tool  string
}

func (c *commandClipboard) ChangeCount(parent context.Context) (uint64, error) {
	if len(c.count) == 0 {
		return 0, errNoChangeCount
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, c.count[0], c.count[1:]...).Output()
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
}

func (c *commandClipboard) Read(parent context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	for _, argv := range c.read {
		if _, err := exec.LookPath(argv[0]); err != nil {
			continue
		}
		out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
		if err == nil {
			return string(out), nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	return "", errors.New(c.tool + " is not available on this computer")
}

func (c *commandClipboard) Write(parent context.Context, text string) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	for _, argv := range c.write {
		if _, err := exec.LookPath(argv[0]); err != nil {
			continue
		}
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Stdin = bytes.NewReader([]byte(text))
		if err := cmd.Run(); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return errors.New(c.tool + " is not available on this computer")
}
