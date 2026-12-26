package deskready

import (
	"slices"
	"strings"
	"testing"
)

func env(vars map[string]string, have ...string) Env {
	return Env{GOOS: "linux", Policy: Policy{Plugin: PluginOn, Level: "ask", AllowDesk: true, AllowInput: true},
		Getenv:   func(k string) string { return vars[k] },
		LookPath: func(n string) bool { return slices.Contains(have, n) }}
}

func route(t *testing.T, r Report, name string) Route {
	t.Helper()
	for _, rt := range r.Routes {
		if rt.Name == name {
			return rt
		}
	}
	t.Fatalf("no %s route in %+v", name, r.Routes)
	return Route{}
}

func TestCinnamonX11ChoosesThePrivateWorkspaceFirst(t *testing.T) {
	r := Check(env(map[string]string{"XDG_SESSION_TYPE": "x11", "XDG_CURRENT_DESKTOP": "X-Cinnamon", "DISPLAY": ":0"},
		"Xvfb", "openbox", "import", "xdotool"))
	if !r.ReadOnly || !r.Supported || r.Desktop != "cinnamon" || r.Compositor != "muffin" || r.Session != "x11" {
		t.Fatalf("report = %+v", r)
	}
	if r.First != "private" {
		t.Errorf("first = %q, want private (even though the own screen is ready)", r.First)
	}
	if names := []string{r.Routes[0].Name, r.Routes[1].Name, r.Routes[2].Name}; !slices.Equal(names, []string{"private", "screen", "greeter"}) {
		t.Errorf("routes in order %v", names)
	}
	p := route(t, r, "private")
	if p.State != Ready || p.Capture != "import" || p.Input != "xdotool" || p.WM != "openbox" || len(p.Install) != 0 {
		t.Errorf("private = %+v", p)
	}
	if s := route(t, r, "screen"); s.State != Ready || s.Input != "xdotool" {
		t.Errorf("screen = %+v", s)
	}
	if len(r.Setup) != 0 {
		t.Errorf("nothing left to set up, got %v", r.Setup)
	}
}

func TestMissingProgramsAreNamedAsPackages(t *testing.T) {
	r := Check(env(map[string]string{"XDG_CURRENT_DESKTOP": "X-Cinnamon", "DISPLAY": ":0"}))
	p := route(t, r, "private")
	if p.State != NeedsSetup || !slices.Equal(p.Install, []string{"xvfb", "openbox", "imagemagick", "xdotool"}) {
		t.Errorf("private = %+v", p)
	}
	if r.First != "private" {
		t.Errorf("first = %q", r.First)
	}
	want := "Install what is missing: sudo apt install xvfb openbox imagemagick xdotool"
	if len(r.Setup) != 1 || r.Setup[0] != want {
		t.Errorf("setup = %q, want one line %q (each package once)", r.Setup, want)
	}
}

func TestCinnamonWaylandScreenIsUnsupported(t *testing.T) {
	r := Check(env(map[string]string{"XDG_SESSION_TYPE": "wayland", "XDG_CURRENT_DESKTOP": "X-Cinnamon", "WAYLAND_DISPLAY": "wayland-0"},
		"Xvfb", "openbox", "scrot", "xdotool", "grim"))
	if s := route(t, r, "screen"); s.State != Unsupported || s.Why == "" || s.Capture != "" {
		t.Errorf("screen = %+v", s)
	}
	if p := route(t, r, "private"); p.State != Ready || p.Capture != "scrot" {
		t.Errorf("private = %+v (an Xvfb desk runs under any session)", p)
	}
	if r.First != "private" {
		t.Errorf("first = %q", r.First)
	}
}

func TestWlrootsScreenIsWatchOnly(t *testing.T) {
	r := Check(env(map[string]string{"WAYLAND_DISPLAY": "wayland-1", "SWAYSOCK": "/run/user/1000/sway.sock"}, "grim", "xdotool"))
	if r.Compositor != "sway" || r.Session != "wayland" {
		t.Fatalf("report = %+v", r)
	}
	s := route(t, r, "screen")
	if s.State != Ready || s.Capture != "grim" || s.Input != "" || s.Access != WatchOnly {
		t.Errorf("screen = %+v: grim, and no mouse or keyboard on Wayland", s)
	}
}

func TestTheGreeterIsAlwaysOffWithNoRecipe(t *testing.T) {
	for _, vars := range []map[string]string{{"DISPLAY": ":0"}, {}, {"WAYLAND_DISPLAY": "w", "XDG_CURRENT_DESKTOP": "GNOME"}} {
		r := Check(env(vars, "Xvfb", "openbox", "import", "xdotool", "grim", "gnome-screenshot"))
		g := route(t, r, "greeter")
		if g.State != Off || len(g.Install) != 0 || g.Capture != "" || g.Input != "" {
			t.Errorf("greeter = %+v", g)
		}
		if r.First == "greeter" {
			t.Error("the greeter is never first")
		}
	}
}

func TestNoSessionStillOffersThePrivateWorkspace(t *testing.T) {
	r := Check(env(map[string]string{}, "Xvfb", "fluxbox", "scrot", "xdotool"))
	if r.Session != "none" || route(t, r, "screen").State != Unsupported || r.First != "private" {
		t.Errorf("report = %+v", r)
	}
}

func TestConfigDecides(t *testing.T) {
	e := env(map[string]string{"DISPLAY": ":0"}, "Xvfb", "openbox", "import", "xdotool")
	e.Policy.AllowDesk = false
	r := Check(e)
	if p := route(t, r, "private"); p.State != Off || p.Machine != Ready || p.Policy == "" {
		t.Errorf("allow_desk false: private = %+v", p)
	}
	if r.First != "screen" {
		t.Errorf("first = %q", r.First)
	}
	e.Policy = Policy{}
	if r := Check(e); len(r.Setup) != 1 || r.Setup[0] == "" {
		t.Errorf("no computer plugin: setup = %q", r.Setup)
	}
}

// The routes' state is the machine's prerequisites and the Link's config together, each kept apart (Machine, Policy),
// and a session the check cannot verify is unknown, never ready.
func TestConfiguredAndUnverified(t *testing.T) {
	x11 := map[string]string{"XDG_SESSION_TYPE": "x11", "XDG_CURRENT_DESKTOP": "X-Cinnamon", "DISPLAY": ":0"}
	all := []string{"Xvfb", "openbox", "import", "xdotool"}
	on := Policy{Plugin: PluginOn, Level: "ask", AllowDesk: true, AllowInput: true}
	check := func(vars map[string]string, p Policy) Report {
		e := env(vars, all...)
		e.Policy = p
		return Check(e)
	}

	t.Run("no plugin offers nothing yet", func(t *testing.T) {
		for _, p := range []Policy{{}, {Plugin: PluginDisabled}, {Plugin: PluginInvalid, Problem: "level is one of …"}} {
			r := check(x11, p)
			for _, name := range []string{"private", "screen"} {
				if rt := route(t, r, name); rt.State != Off || rt.Machine != Ready || rt.Access != "" || rt.Policy == "" {
					t.Errorf("plugin %q: %s = %+v, want off with the machine ready", p.Plugin, name, rt)
				}
			}
			if r.First != "" {
				t.Errorf("plugin %q: first = %q, want none while nothing is offered", p.Plugin, r.First)
			}
		}
		r := check(x11, Policy{})
		if len(r.Setup) != 1 || !strings.Contains(r.Setup[0], "--computer ask") || !strings.Contains(r.Setup[0], "private route would come first") {
			t.Errorf("setup = %q", r.Setup)
		}
	})

	t.Run("observe is watch only", func(t *testing.T) {
		p := on
		p.Level = "observe"
		r := check(x11, p)
		s := route(t, r, "screen")
		if s.State != Ready || s.Access != WatchOnly || s.Input != "" || s.Policy == "" {
			t.Errorf("screen = %+v, want ready, watch only, no input tool", s)
		}
		if pr := route(t, r, "private"); pr.State != Off || pr.Machine != Ready {
			t.Errorf("private = %+v: starting a desk acts, and observe refuses it", pr)
		}
		if r.First != "screen" {
			t.Errorf("first = %q", r.First)
		}
	})

	t.Run("a latched stop is observe only", func(t *testing.T) {
		p := on
		p.Stopped = true
		r := check(x11, p)
		if s := route(t, r, "screen"); s.Access != WatchOnly || s.Input != "" {
			t.Errorf("screen = %+v", s)
		}
		if pr := route(t, r, "private"); pr.State != Off {
			t.Errorf("private = %+v", pr)
		}
	})

	t.Run("input off is watch only", func(t *testing.T) {
		p := on
		p.AllowInput = false
		r := check(x11, p)
		for _, name := range []string{"private", "screen"} {
			if rt := route(t, r, name); rt.State != Ready || rt.Access != WatchOnly || rt.Input != "" {
				t.Errorf("%s = %+v, want ready and watch only", name, rt)
			}
		}
	})

	t.Run("a desk host for other people offers nothing of its own", func(t *testing.T) {
		p := on
		p.Shared = true
		r := check(x11, p)
		if route(t, r, "private").State != Off || route(t, r, "screen").State != Off || r.First != "" {
			t.Errorf("report = %+v", r)
		}
	})

	t.Run("an unverified session is unknown", func(t *testing.T) {
		for _, vars := range []map[string]string{
			{"XDG_SESSION_TYPE": "x11", "XDG_CURRENT_DESKTOP": "X-Cinnamon"},
			{"XDG_SESSION_TYPE": "wayland", "XDG_CURRENT_DESKTOP": "GNOME"},
			{"XDG_SESSION_TYPE": "wayland", "DISPLAY": ":0"},
			{"XDG_SESSION_TYPE": "x11", "WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"},
		} {
			r := check(vars, on)
			s := route(t, r, "screen")
			if r.Session != Unknown || s.State != Unknown || s.Machine != Unknown || s.Access != "" || s.Why == "" {
				t.Errorf("%v: session %q, screen = %+v, want unknown", vars, r.Session, s)
			}
			if r.First != "private" || route(t, r, "private").State != Ready {
				t.Errorf("%v: the private workspace needs no session: %+v", vars, r)
			}
			if !slices.ContainsFunc(r.Setup, func(l string) bool { return strings.Contains(l, "inside your desktop session") }) {
				t.Errorf("%v: setup = %q", vars, r.Setup)
			}
		}
	})

	t.Run("an unknown Wayland compositor is unknown", func(t *testing.T) {
		r := check(map[string]string{"WAYLAND_DISPLAY": "wayland-0", "XDG_CURRENT_DESKTOP": "niri"}, on)
		if s := route(t, r, "screen"); s.State != Unknown || s.Why == "" {
			t.Errorf("screen = %+v", s)
		}
	})
}

func TestOffLinux(t *testing.T) {
	e := env(map[string]string{"DISPLAY": ":0"}, "Xvfb")
	e.GOOS = "darwin"
	r := Check(e)
	if r.Supported || len(r.Routes) != 0 || r.First != "" || !r.ReadOnly {
		t.Errorf("report = %+v", r)
	}
}
