package deskready

import (
	"slices"
	"testing"
)

func env(vars map[string]string, have ...string) Env {
	return Env{GOOS: "linux", Computer: "on",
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
	if s.State != Ready || s.Capture != "grim" || s.Input != "" {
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
	e.Computer = "desk off"
	r := Check(e)
	if p := route(t, r, "private"); p.State != Off {
		t.Errorf("allow_desk false: private = %+v", p)
	}
	if r.First != "screen" {
		t.Errorf("first = %q", r.First)
	}
	e.Computer = ""
	if r := Check(e); len(r.Setup) != 1 || r.Setup[0] == "" {
		t.Errorf("no computer plugin: setup = %q", r.Setup)
	}
}

func TestOffLinux(t *testing.T) {
	e := env(map[string]string{"DISPLAY": ":0"}, "Xvfb")
	e.GOOS = "darwin"
	r := Check(e)
	if r.Supported || len(r.Routes) != 0 || r.First != "" || !r.ReadOnly {
		t.Errorf("report = %+v", r)
	}
}
