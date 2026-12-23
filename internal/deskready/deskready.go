// Package deskready says, before any setup, which desk routes a Linux computer can offer an agent: a private
// workspace of its own (an Xvfb desk, off the person's screen), the person's own screen, and the login screen. It only
// reads the environment and looks for programs on PATH: it starts, installs and changes nothing.
package deskready

import (
	"slices"
	"strings"
)

// Route states. State is what an agent gets now: the machine's prerequisites (Machine) and the Link's own config
// (Policy) together.
const (
	Ready       = "ready"       // everything it needs is here, and the Link's config offers it
	NeedsSetup  = "needs setup" // supported and offered, but programs are missing (Install names them)
	Unsupported = "unsupported" // this session or compositor cannot carry it
	Unknown     = "unknown"     // the check cannot tell from here (Why says what it could not verify)
	Off         = "off"         // never offered, or not offered by the Link's config (Policy says why)
)

// What an agent may do on a route.
const (
	Use       = "use"        // see the screen and use the mouse and keyboard (approved one by one at level ask)
	WatchOnly = "watch only" // see the screen, never act
)

// The computer plugin's state in the Link's config.
const (
	PluginMissing  = ""         // no computer plugin in config.json
	PluginOn       = "on"       // configured and enabled
	PluginDisabled = "disabled" // configured with disabled: true
	PluginInvalid  = "invalid"  // configured, but the plugin refuses its config (Problem says why) and offers nothing
)

// Policy is what the Link's own configuration (config.json and the persisted stop) allows, whatever the machine has.
type Policy struct {
	Plugin     string // PluginMissing, PluginOn, PluginDisabled or PluginInvalid
	Problem    string // why the config is invalid
	Level      string // observe, ask, trusted or full; the plugin's default is observe
	AllowDesk  bool   // allow_desk (the plugin's default is true)
	AllowInput bool   // allow_input (the plugin's default is true)
	Shared     bool   // desk_isolation sandbox: a desk host for other people, offering nothing of the machine itself
	Stopped    bool   // a stop is latched: the plugin acts as observe until openvibe-link resume
}

// Env is what the check reads; tests give their own.
type Env struct {
	GOOS     string
	Getenv   func(string) string
	LookPath func(string) bool
	Policy   Policy
	// Service: the Link runs here as a system service, so Getenv and LookPath are the service's environment (the
	// computer plugin's env entries over it), not the shell the check runs in. A service gets no session's display.
	Service bool
}

// Route is one way an agent can see and use this computer.
type Route struct {
	Name    string   `json:"name"`              // private, screen or greeter
	State   string   `json:"state"`             // ready, needs setup, unsupported, unknown or off
	Machine string   `json:"machine"`           // the prerequisites alone: ready, needs setup, unsupported or unknown
	Access  string   `json:"access,omitempty"`  // use or watch only, when the state is ready or needs setup
	What    string   `json:"what"`              // one plain line for a person
	Capture string   `json:"capture,omitempty"` // the screenshot tool it would use
	Input   string   `json:"input,omitempty"`   // the mouse and keyboard tool it would use
	WM      string   `json:"window_manager,omitempty"`
	Install []string `json:"install,omitempty"` // Debian, Ubuntu and Mint package names that are missing
	Why     string   `json:"why,omitempty"`     // why the machine cannot carry it, cannot tell, or limits it
	Policy  string   `json:"policy,omitempty"`  // why the Link's config turns it off or limits it
}

// Report is the whole read-only answer.
type Report struct {
	ReadOnly   bool     `json:"read_only"` // always true: the check changed nothing
	Supported  bool     `json:"supported"` // false off Linux
	Session    string   `json:"session"`   // x11, wayland, none, or unknown when the session's variables disagree
	Desktop    string   `json:"desktop,omitempty"`
	Compositor string   `json:"compositor,omitempty"`
	Service    bool     `json:"service,omitempty"` // the Link runs as a system service: its plugin sees the service's environment
	First      string   `json:"first,omitempty"`   // the route an agent gets first now (empty: none is offered)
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
	r := Report{ReadOnly: true}
	if e.GOOS != "linux" {
		r.Session = "none"
		r.Routes = []Route{}
		r.Setup = []string{"Desk routes are checked on Linux only."}
		return r
	}
	r.Supported, r.Service = true, e.Service
	sess, sessWhy := session(e)
	r.Session = sess
	r.Desktop, r.Compositor = desktop(e)
	private, screen := privateRoute(e), screenRoute(e, sess, sessWhy, r.Compositor)
	greeter := Route{Name: "greeter", State: Off, Machine: Unsupported, What: "the login screen",
		Why: "it runs before anyone signs in and needs root, so the Link never offers it"}
	applyPolicy(&private, e.Policy)
	applyPolicy(&screen, e.Policy)
	r.Routes = []Route{private, screen, greeter}
	// The private workspace comes first wherever it can run (on Cinnamon too, where the person's own screen also
	// works): the agent then never shares the person's windows, mouse or keyboard. First is only ever a route the
	// Link's config offers now; would is the one that would come first once the config offers it.
	r.First = firstOf(private.State, screen.State)
	would := firstOf(private.Machine, screen.Machine)
	var pkgs []string
	for _, rt := range r.Routes {
		if rt.State == Off && !offWhileUnset(e.Policy) {
			continue // turned off by a choice in the config: its programs are not needed
		}
		for _, p := range rt.Install {
			if !slices.Contains(pkgs, p) {
				pkgs = append(pkgs, p)
			}
		}
	}
	if len(pkgs) > 0 {
		r.Setup = append(r.Setup, "Install what is missing: sudo apt install "+strings.Join(pkgs, " "))
	}
	if sess == Unknown {
		r.Setup = append(r.Setup, "Run this check from a terminal inside your desktop session: "+sessWhy+".")
	}
	r.Setup = append(r.Setup, policySetup(e.Policy, would)...)
	return r
}

func firstOf(private, screen string) string {
	switch {
	case private == Ready || private == NeedsSetup:
		return "private"
	case screen == Ready || screen == NeedsSetup:
		return "screen"
	}
	return ""
}

// offWhileUnset: every route is off only because the computer plugin is not on yet (missing or disabled), not because
// of a choice that keeps it off once it is.
func offWhileUnset(p Policy) bool { return p.Plugin == PluginMissing || p.Plugin == PluginDisabled }

// observeOnly: the plugin refuses every acting command (level observe, or a stop latched).
func observeOnly(p Policy) bool { return p.Stopped || p.Level == "" || p.Level == "observe" }

// applyPolicy sets the route's state from its prerequisites (Machine) and the Link's config, which always wins.
func applyPolicy(rt *Route, p Policy) {
	rt.State = rt.Machine
	if (rt.State == Ready || rt.State == NeedsSetup) && rt.Access == "" {
		rt.Access = Use
	}
	off := ""
	switch {
	case p.Plugin == PluginMissing:
		off = "the computer plugin is not configured, so the Link offers no route yet"
	case p.Plugin == PluginDisabled:
		off = "the computer plugin is disabled in the Link's config"
	case p.Plugin == PluginInvalid:
		off = "the computer plugin refuses its config (" + p.Problem + "), so it offers nothing"
	case p.Shared:
		off = "a desk host for other people (desk_isolation: sandbox) never offers the machine's own screen or desk"
	case rt.Name == "private" && !p.AllowDesk:
		off = "allow_desk is false in the Link's config"
	case rt.Name == "private" && p.Stopped:
		off = "a stop is latched: starting a private workspace acts, and the plugin is observe only until resume"
	case rt.Name == "private" && observeOnly(p):
		off = "level observe: starting a private workspace acts, and observe refuses it"
	}
	if off != "" {
		rt.State, rt.Access, rt.Policy = Off, "", off
		return
	}
	if rt.State != Ready && rt.State != NeedsSetup {
		rt.Access = ""
		return
	}
	switch {
	case p.Stopped:
		rt.Access, rt.Policy = WatchOnly, "a stop is latched: watch only until openvibe-link resume"
	case observeOnly(p):
		rt.Access, rt.Policy = WatchOnly, "level observe: the agent can look but never act"
	case !p.AllowInput:
		rt.Access, rt.Policy = WatchOnly, "allow_input is false in the Link's config: watch only"
	}
	if rt.Access == WatchOnly {
		rt.Input = "" // no mouse or keyboard tool is used on a watch-only route
	}
}

// policySetup is what the Link's config still needs, in plain lines.
func policySetup(p Policy, would string) []string {
	then := ""
	if would != "" {
		then = " The " + would + " route would come first."
	}
	switch {
	case p.Plugin == PluginMissing:
		return []string{"Turn on the computer plugin: install the Link with --computer ask (docs/computer.md)." + then}
	case p.Plugin == PluginDisabled:
		return []string{`Turn on the computer plugin: it is "disabled": true in the Link's config.` + then}
	case p.Plugin == PluginInvalid:
		return []string{"Fix the computer plugin's config: " + p.Problem + "."}
	case p.Shared:
		return []string{"This computer is a desk host for other people (desk_isolation: sandbox): it lends desks, never its own."}
	}
	var out []string
	if !p.AllowDesk {
		out = append(out, `The private workspace is off in the Link's config (allow_desk: false).`)
	}
	switch {
	case p.Stopped:
		out = append(out, "A stop is latched: the computer plugin is observe only until openvibe-link resume.")
	case observeOnly(p):
		out = append(out, "The computer plugin's level is observe: an agent can look but not act. Set level ask to let it act with your approval.")
	case !p.AllowInput:
		out = append(out, "Mouse and keyboard are off in the Link's config (allow_input: false): watch only.")
	}
	return out
}

// session is the graphical session as the programs would see it: a display variable says where X11 or Wayland is,
// and XDG_SESSION_TYPE alone (with neither) cannot be verified from here. why says what could not be verified.
func session(e Env) (string, string) {
	t := strings.ToLower(e.Getenv("XDG_SESSION_TYPE"))
	wl, x := e.Getenv("WAYLAND_DISPLAY") != "", e.Getenv("DISPLAY") != ""
	switch {
	case wl && t == "x11":
		return Unknown, "XDG_SESSION_TYPE says x11 but WAYLAND_DISPLAY is set"
	case wl:
		return "wayland", ""
	case x && t == "wayland":
		return Unknown, "XDG_SESSION_TYPE says wayland but only DISPLAY is set (an X11 display inside Wayland shows only X11 windows)"
	case x:
		return "x11", ""
	case t == "x11":
		return Unknown, "XDG_SESSION_TYPE says x11 but DISPLAY is not set here"
	case t == "wayland":
		return Unknown, "XDG_SESSION_TYPE says wayland but WAYLAND_DISPLAY is not set here"
	}
	return "none", ""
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

// privateRoute is the private workspace: an Xvfb display of its own, which runs under any session (or none). It
// reports the prerequisites only; applyPolicy adds the Link's config.
func privateRoute(e Env) Route {
	rt := Route{Name: "private", What: "a private workspace of its own, off your screen"}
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
	rt.Machine = Ready
	if len(rt.Install) > 0 {
		rt.Machine = NeedsSetup
	}
	return rt
}

// screenRoute is the person's own screen: X11 under any window manager; Wayland only where grim can read it (a
// wlroots compositor), and then without mouse and keyboard. It reports the prerequisites only.
func screenRoute(e Env, sess, sessWhy, comp string) Route {
	rt := Route{Name: "screen", What: "your own screen, while you are signed in"}
	switch {
	case sess == Unknown:
		rt.Machine, rt.Why = Unknown, "the session could not be verified: "+sessWhy
		return rt
	case sess == "none" && e.Service:
		rt.Machine = Unsupported
		rt.Why = "the Link runs as a system service, which never gets your session's DISPLAY or WAYLAND_DISPLAY: " +
			"name them (and XAUTHORITY) in the computer plugin's env, or run the Link in your session (openvibe-link run)"
		return rt
	case sess == "none":
		rt.Machine, rt.Why = Unsupported, "no signed-in graphical session here"
		return rt
	case sess == "wayland" && comp == "":
		rt.Machine = Unknown
		rt.Why = "this Wayland compositor is not one the check knows; grim reads only wlroots compositors (sway, Hyprland…)"
		return rt
	case sess == "wayland" && !slices.Contains(wlroots, comp):
		rt.Machine = Unsupported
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
		rt.Access, rt.Why = WatchOnly, "watch only: Wayland has no general mouse and keyboard tool yet"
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
	rt.Machine = Ready
	if len(rt.Install) > 0 {
		rt.Machine = NeedsSetup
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
