// Package deskready says, before any setup, which desk routes a Linux computer can offer an agent: a private
// workspace of its own (an Xvfb desk, off the person's screen), the person's own screen, and the login screen. It only
// reads the environment and looks for programs on PATH: it starts, installs and changes nothing.
package deskready

import (
	"slices"
	"strings"
)

// Route states.
const (
	Ready       = "ready"       // everything it needs is here
	NeedsSetup  = "needs setup" // supported here, but programs are missing (Install names them)
	Unsupported = "unsupported" // this session or compositor cannot carry it
	Off         = "off"         // never offered, or turned off in the Link's config
)

// Env is what the check reads; tests give their own.
type Env struct {
	GOOS     string
	Getenv   func(string) string
	LookPath func(string) bool
	// Computer: "on" when the computer plugin is configured with desks allowed, "desk off" when allow_desk is false,
	// "" when the plugin is not configured (the check still reports what the machine could do).
	Computer string
}

// Route is one way an agent can see and use this computer.
type Route struct {
	Name    string   `json:"name"`              // private, screen or greeter
	State   string   `json:"state"`             // ready, needs setup, unsupported or off
	What    string   `json:"what"`              // one plain line for a person
	Capture string   `json:"capture,omitempty"` // the screenshot tool it would use
	Input   string   `json:"input,omitempty"`   // the mouse and keyboard tool it would use
	WM      string   `json:"window_manager,omitempty"`
	Install []string `json:"install,omitempty"` // Debian, Ubuntu and Mint package names that are missing
	Why     string   `json:"why,omitempty"`     // why it is unsupported or off
}

// Report is the whole read-only answer.
type Report struct {
	ReadOnly   bool     `json:"read_only"` // always true: the check changed nothing
	Supported  bool     `json:"supported"` // false off Linux
	Session    string   `json:"session"`   // x11, wayland or none
	Desktop    string   `json:"desktop,omitempty"`
	Compositor string   `json:"compositor,omitempty"`
	First      string   `json:"first,omitempty"` // the route to choose first
	Routes     []Route  `json:"routes"`
	Setup      []string `json:"setup,omitempty"` // what is left to do, in order
}

// The window managers a private desk starts (plugins/computer desk.py WINDOW_MANAGERS) and the wlroots compositors
// whose screen grim can read (wlr-screencopy). GNOME's, KDE's and Cinnamon's Wayland compositors do not offer it.
var (
	windowManagers = []string{"metacity", "openbox", "xfwm4", "fluxbox"}
	wlroots        = []string{"sway", "hyprland", "river", "wayfire", "labwc"}
)

// compositors maps a desktop name (XDG_CURRENT_DESKTOP, lower case) to its compositor.
var compositors = map[string]string{
	"cinnamon": "muffin", "x-cinnamon": "muffin", "gnome": "mutter", "ubuntu": "mutter", "budgie": "mutter",
	"kde": "kwin", "plasma": "kwin", "xfce": "xfwm4", "mate": "marco",
	"sway": "sway", "hyprland": "hyprland", "river": "river", "wayfire": "wayfire", "labwc": "labwc",
}

// Check builds the report. It never runs a program.
func Check(e Env) Report {
	r := Report{ReadOnly: true, Session: session(e)}
	if e.GOOS != "linux" {
		r.Routes = []Route{}
		r.Setup = []string{"Desk routes are checked on Linux only."}
		return r
	}
	r.Supported = true
	r.Desktop, r.Compositor = desktop(e)
	private, screen := privateRoute(e), screenRoute(e, r.Session, r.Compositor)
	greeter := Route{Name: "greeter", State: Off, What: "the login screen",
		Why: "it runs before anyone signs in and needs root, so the Link never offers it"}
	r.Routes = []Route{private, screen, greeter}
	// The private workspace comes first wherever it can run (on Cinnamon too, where the person's own screen also
	// works): the agent then never shares the person's windows, mouse or keyboard.
	switch {
	case private.State == Ready || private.State == NeedsSetup:
		r.First = "private"
	case screen.State == Ready || screen.State == NeedsSetup:
		r.First = "screen"
	}
	var pkgs []string
	for _, rt := range r.Routes {
		for _, p := range rt.Install {
			if !slices.Contains(pkgs, p) {
				pkgs = append(pkgs, p)
			}
		}
	}
	if len(pkgs) > 0 {
		r.Setup = append(r.Setup, "Install what is missing: sudo apt install "+strings.Join(pkgs, " "))
	}
	switch e.Computer {
	case "":
		r.Setup = append(r.Setup, "Turn on the computer plugin: install the Link with --computer ask (docs/computer.md).")
	case "desk off":
		r.Setup = append(r.Setup, `The private workspace is off in the Link's config (allow_desk: false).`)
	}
	return r
}

func session(e Env) string {
	switch t := strings.ToLower(e.Getenv("XDG_SESSION_TYPE")); {
	case t == "wayland" || t == "x11":
		return t
	case e.Getenv("WAYLAND_DISPLAY") != "":
		return "wayland"
	case e.Getenv("DISPLAY") != "":
		return "x11"
	}
	return "none"
}

// desktop names the desktop and its compositor from the session's own variables.
func desktop(e Env) (string, string) {
	name := ""
	for _, v := range []string{"XDG_CURRENT_DESKTOP", "XDG_SESSION_DESKTOP", "DESKTOP_SESSION"} {
		if s := e.Getenv(v); s != "" {
			name = strings.ToLower(strings.Split(s, ":")[0])
			break
		}
	}
	name = strings.TrimPrefix(name, "x-")
	switch {
	case e.Getenv("HYPRLAND_INSTANCE_SIGNATURE") != "":
		return orName(name, "hyprland"), "hyprland"
	case e.Getenv("SWAYSOCK") != "":
		return orName(name, "sway"), "sway"
	}
	if c, ok := compositors[name]; ok {
		return name, c
	}
	return name, ""
}

func orName(name, fallback string) string {
	if name == "" {
		return fallback
	}
	return name
}

// privateRoute is the private workspace: an Xvfb display of its own, which runs under any session (or none).
func privateRoute(e Env) Route {
	rt := Route{Name: "private", What: "a private workspace of its own, off your screen"}
	if e.Computer == "desk off" {
		rt.State, rt.Why = Off, "allow_desk is false in the Link's config"
		return rt
	}
	if !e.LookPath("Xvfb") {
		rt.Install = append(rt.Install, "xvfb")
	}
	if rt.WM = first(e, windowManagers); rt.WM == "" {
		rt.Install = append(rt.Install, "openbox")
	}
	if rt.Capture = first(e, []string{"import", "scrot"}); rt.Capture == "" {
		rt.Install = append(rt.Install, "imagemagick")
	}
	if e.LookPath("xdotool") {
		rt.Input = "xdotool"
	} else {
		rt.Install = append(rt.Install, "xdotool")
	}
	rt.State = Ready
	if len(rt.Install) > 0 {
		rt.State = NeedsSetup
	}
	return rt
}

// screenRoute is the person's own screen: X11 under any window manager; Wayland only where grim can read it (a
// wlroots compositor), and then without mouse and keyboard.
func screenRoute(e Env, sess, comp string) Route {
	rt := Route{Name: "screen", What: "your own screen, while you are signed in"}
	switch {
	case sess == "none":
		rt.State, rt.Why = Unsupported, "no signed-in graphical session here"
		return rt
	case sess == "wayland" && !slices.Contains(wlroots, comp):
		rt.State = Unsupported
		rt.Why = "this Wayland compositor does not let other programs read the screen; sign in to an X11 session"
		if comp == "muffin" {
			rt.Why = `Cinnamon on Wayland does not let other programs read the screen; choose "Cinnamon" (X11) when you sign in`
		}
		return rt
	case sess == "wayland":
		if e.LookPath("grim") {
			rt.Capture = "grim"
		} else {
			rt.Install = append(rt.Install, "grim")
		}
		rt.Why = "watch only: Wayland has no general mouse and keyboard tool yet"
	default:
		if rt.Capture = first(e, []string{"import", "scrot", "gnome-screenshot"}); rt.Capture == "" {
			rt.Install = append(rt.Install, "imagemagick")
		}
		if e.LookPath("xdotool") {
			rt.Input = "xdotool"
		} else {
			rt.Install = append(rt.Install, "xdotool")
		}
	}
	rt.State = Ready
	if len(rt.Install) > 0 {
		rt.State = NeedsSetup
	}
	return rt
}

func first(e Env, names []string) string {
	for _, n := range names {
		if e.LookPath(n) {
			return n
		}
	}
	return ""
}
