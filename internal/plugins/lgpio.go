package plugins

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// lgpio (the GPIO library under gpiozero on a Raspberry Pi 5 and Raspberry Pi OS trixie) makes its notification pipes
// in its working directory: LG_WD, else the process's own. A plugin runs where the Link service runs (/, read-only to
// the openvibe-link user), so lgpio could not make them, gpiozero fell back to a pin factory with no hardware PWM and no
// edge timing, and the Adeept robot came up "faults: buzzer, ultrasonic" (11-29, ov-mecanum). Each plugin gets its own
// writable folder unless its environment already names one.

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// lgpioDir is the plugin's own folder for lgpio's files, made if missing (empty when it cannot be made).
func lgpioDir(name string) string {
	n := strings.TrimLeft(unsafeName.ReplaceAllString(name, "_"), ".")
	if n == "" {
		n = "plugin"
	}
	dir := filepath.Join(os.TempDir(), "openvibe-link-lgpio", n)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	return dir
}

// withLgpioDir adds LG_WD=<the plugin's folder> to env unless an entry already sets LG_WD.
func withLgpioDir(env []string, name string) []string {
	for _, e := range env {
		if strings.HasPrefix(e, "LG_WD=") {
			return env
		}
	}
	if dir := lgpioDir(name); dir != "" {
		return append(env, "LG_WD="+dir)
	}
	return env
}
