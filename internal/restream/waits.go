package restream

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// waitFile is what Link's service writes while "Send my streams from this machine" is on and it does not send: what
// it waits for, for `openvibe-link restream status` and the panel. It holds no key, no token and no address.
const waitFile = "restream-waits.json"

// What the service waits for.
const (
	WaitFFmpeg   = "ffmpeg"   // no ffmpeg here; Do is the one command that installs it
	WaitPairing  = "pairing"  // this machine is not added to OpenVibe yet
	WaitStop     = "stop"     // a stop is latched: everything on this machine is stopped
	WaitByHand   = "by-hand"  // `openvibe-link restream start` runs by hand here
	WaitRestart  = "restart"  // the last run ended with Do; it starts again by itself at Again
	WaitStarting = "starting" // a run began and has not signed in to OpenRestream yet
)

// Wait is why the service does not send now.
type Wait struct {
	For   string    `json:"for"`
	Do    string    `json:"do,omitempty"`
	Again time.Time `json:"again,omitzero"`
	At    time.Time `json:"at"`
}

// WriteWait is for the service, each time what it waits for changes.
func WriteWait(dir string, w Wait) error { return writeJSON(dir, waitFile, w) }

// ClearWait is for the service once the switch is off or the service ends.
func ClearWait(dir string) { _ = os.Remove(filepath.Join(dir, waitFile)) }

// ReadWait is what the service last said it waits for; false when it says nothing (off, or no service).
func ReadWait(dir string) (Wait, bool) {
	var w Wait
	b, err := os.ReadFile(filepath.Join(dir, waitFile))
	if err != nil || json.Unmarshal(b, &w) != nil || w.For == "" {
		return Wait{}, false
	}
	return w, true
}

// Say is the switch, what it waits for and the one thing to do, in one or two sentences: the same words for
// `openvibe-link restream status` and the panel. It is for a switch that is on and a machine that does not send.
func (w Wait) Say(now time.Time) string {
	switch w.For {
	case WaitFFmpeg:
		do := "get it from https://ffmpeg.org/download.html"
		if w.Do != "" {
			do = w.Do
		}
		return "On. It waits for ffmpeg: " + do + ". Link tries again every minute."
	case WaitPairing:
		return "On. It waits for this machine to be added to OpenVibe: add it on openvibe.bot/machines. Link tries again every minute."
	case WaitStop:
		return "On. It waits: everything is stopped on this machine. It sends again after: openvibe-link resume"
	case WaitByHand:
		return "On. It waits: `openvibe-link restream start` runs by hand here. Link's service sends once that ends."
	case WaitRestart:
		s := "On. The last try ended"
		if w.Do != "" {
			s += " (" + w.Do + ")"
		}
		if d := w.Again.Sub(now).Round(time.Second); d > 0 {
			return s + ". Link starts it again in " + d.String() + "."
		}
		return s + ". Link starts it again now."
	}
	return "On. It is starting."
}
