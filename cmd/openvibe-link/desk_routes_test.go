package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/deskready"
)

func fakeCinnamon(t *testing.T, have ...string) {
	t.Helper()
	old := deskEnv
	vars := map[string]string{"XDG_SESSION_TYPE": "x11", "XDG_CURRENT_DESKTOP": "X-Cinnamon", "DISPLAY": ":0"}
	deskEnv = func() deskready.Env {
		return deskready.Env{GOOS: "linux", Getenv: func(k string) string { return vars[k] },
			LookPath: func(n string) bool { return slices.Contains(have, n) }}
	}
	t.Cleanup(func() { deskEnv = old })
	units := deskServiceUnits
	deskServiceUnits = []string{filepath.Join(t.TempDir(), "no-link.service")} // no Link service on this machine
	t.Cleanup(func() { deskServiceUnits = units })
	probe := deskVAAPI
	deskVAAPI = func(context.Context) error { return errors.New("no GPU render device") } // never a real ffmpeg
	t.Cleanup(func() { deskVAAPI = probe })
}

// One desk check answers both questions: the desk routes first, then whether VA-API encoded a test frame and
// which encoder screen.encoder asks for, in the text and in the JSON (the routes' fields stay at the top level).
func TestDeskCheckShowsTheRoutesAndTheEncoder(t *testing.T) {
	fakeCinnamon(t, "Xvfb", "openbox", "import", "xdotool")
	deskVAAPI = func(context.Context) error { return nil }
	home := t.TempDir()
	cfg := `{"plugins": [{"name": "computer", "config": {"level": "ask"}}], "screen": {"encoder": "vaapi"}}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"desk", "check", "--home", home}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	text := out.String()
	routes, gpu := strings.Index(text, "private  ready"), strings.Index(text, "VA-API H.264: available on "+vaapiDevice+"\n")
	if routes < 0 || gpu < routes || !strings.Contains(text, "Encoder:      vaapi (screen.encoder in "+filepath.Join(home, "config.json")) {
		t.Fatalf("text:\n%s", text)
	}
	var both deskCheckReport
	out.Reset()
	if code := run([]string{"desk", "check", "--json", "--home", home}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if err := json.Unmarshal(out.Bytes(), &both); err != nil {
		t.Fatal(err)
	}
	if both.First != "private" || !both.VAAPI.Available || both.VAAPI.Device != vaapiDevice || both.Encoder != "vaapi" {
		t.Errorf("json = %s", out.String())
	}

	deskVAAPI = func(context.Context) error {
		return errors.New("ffmpeg is not installed; ov-desk needs it for the GPU")
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"plugins": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run([]string{"desk", "check", "--json", "--home", home}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if err := json.Unmarshal(out.Bytes(), &both); err != nil {
		t.Fatal(err)
	}
	if both.VAAPI.Available || !strings.Contains(both.VAAPI.Reason, "ffmpeg is not installed") || both.Encoder != "openh264" {
		t.Errorf("no ffmpeg, no setting: %s", out.String())
	}
}

func TestDeskCheckIsReadOnlyAndNamesTheRoutes(t *testing.T) {
	fakeCinnamon(t, "Xvfb", "import")
	home := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"desk", "check", "--home", home}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	text := out.String()
	// No computer plugin yet: nothing is offered, and each route says what the computer itself has.
	for _, want := range []string{"read-only", "cinnamon (x11, compositor muffin)", "First:    none",
		"private  off", "screen   off", "this computer: needs setup", "greeter  off", "sudo apt install openbox xdotool",
		"--computer ask", "The private route would come first"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("desk check wrote %v into its home", entries)
	}
}

func TestDeskCheckJSONReadsTheConfig(t *testing.T) {
	fakeCinnamon(t, "Xvfb", "openbox", "import", "xdotool")
	home := t.TempDir()
	cfg := `{"plugins": [{"name": "computer", "config": {"level": "ask", "allow_desk": false}}]}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"desk", "--json", "check", "--home", home}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var r deskready.Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if !r.ReadOnly || r.First != "screen" || r.Routes[0].Name != "private" || r.Routes[0].State != deskready.Off {
		t.Errorf("report = %+v", r)
	}
}

func TestDeskWithoutCheckIsUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"desk", "start"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "desk check") {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}

func deskJSON(t *testing.T, args ...string) deskready.Report {
	t.Helper()
	var out, errb bytes.Buffer
	if code := run(args, &out, &errb); code != 0 {
		t.Fatalf("%v: exit %d: %s", args, code, errb.String())
	}
	var r deskready.Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("%v: %v in %q", args, err, out.String())
	}
	return r
}

func deskRoute(t *testing.T, r deskready.Report, name string) deskready.Route {
	t.Helper()
	for _, rt := range r.Routes {
		if rt.Name == name {
			return rt
		}
	}
	t.Fatalf("no %s route in %+v", name, r.Routes)
	return deskready.Route{}
}

// The global flags come before or after the command (the usage says so): both give the same read-only report, and
// neither starts the guided first run (which would make the home's directories and files).
func TestDeskCheckFlagPosition(t *testing.T) {
	fakeCinnamon(t, "Xvfb", "openbox", "import", "xdotool")
	home := t.TempDir()
	cfg := `{"plugins": [{"name": "computer", "config": {"level": "ask", "allow_desk": false}}]}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	want := deskJSON(t, "desk", "check", "--json", "--home", home)
	if want.First != "screen" || deskRoute(t, want, "private").State != deskready.Off {
		t.Fatalf("after the command: %+v", want)
	}
	for _, args := range [][]string{
		{"--home", home, "desk", "check", "--json"},
		{"--home=" + home, "desk", "--json", "check"},
		{"--log-level", "debug", "--home", home, "desk", "check", "--json"},
	} {
		if got := deskJSON(t, args...); !reflect.DeepEqual(got, want) {
			t.Errorf("%v:\n got %+v\nwant %+v", args, got, want)
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) != 1 {
		t.Errorf("desk check wrote into its home: %v", entries)
	}
}

// The report is the Link's own policy, read as the plugin reads it, beside what the machine has: a plugin with no
// level is at observe (watch only, no private workspace), allow_input false is watch only, the plugin's env entries are
// the session it sees, and a latched stop holds it at observe.
func TestDeskCheckReadsThePolicyAndTheStop(t *testing.T) {
	fakeCinnamon(t, "Xvfb", "openbox", "import", "xdotool")
	write := func(home, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	home := t.TempDir()
	write(home, "config.json", `{"plugins": [{"name": "computer", "config": {}}]}`)
	r := deskJSON(t, "desk", "check", "--json", "--home", home)
	if s := deskRoute(t, r, "screen"); s.State != deskready.Ready || s.Access != deskready.WatchOnly || s.Input != "" {
		t.Errorf("default level observe: screen = %+v", s)
	}
	if p := deskRoute(t, r, "private"); p.State != deskready.Off || p.Machine != deskready.Ready {
		t.Errorf("default level observe: private = %+v", p)
	}

	home = t.TempDir()
	write(home, "config.json", `{"plugins": [{"name": "computer", "config": {"level": "ask", "allow_input": false}}]}`)
	r = deskJSON(t, "desk", "check", "--json", "--home", home)
	if s := deskRoute(t, r, "screen"); s.Access != deskready.WatchOnly || s.Input != "" {
		t.Errorf("allow_input false: screen = %+v", s)
	}

	home = t.TempDir()
	write(home, "config.json", `{"plugins": [{"name": "computer", "config": {"level": "Sudo"}}]}`)
	r = deskJSON(t, "desk", "check", "--json", "--home", home)
	if r.First != "" || deskRoute(t, r, "screen").State != deskready.Off {
		t.Errorf("a level the plugin refuses: %+v", r)
	}

	home = t.TempDir()
	write(home, "config.json", `{"plugins": [{"name": "computer", "disabled": true, "config": {"level": "full"}}]}`)
	r = deskJSON(t, "desk", "check", "--json", "--home", home)
	if r.First != "" || deskRoute(t, r, "private").State != deskready.Off || deskRoute(t, r, "private").Machine != deskready.Ready {
		t.Errorf("a disabled plugin: %+v", r)
	}

	home = t.TempDir()
	write(home, "config.json", `{"plugins": [{"name": "computer", "env": {"DISPLAY": ""}, "config": {"level": "ask"}}]}`)
	r = deskJSON(t, "desk", "check", "--json", "--home", home)
	if r.Session != deskready.Unknown || deskRoute(t, r, "screen").State != deskready.Unknown {
		t.Errorf("the plugin's own env has no display: %+v", r)
	}

	home = t.TempDir()
	write(home, "config.json", `{"plugins": [{"name": "computer", "config": {"level": "ask"}}]}`)
	write(home, "latch.json", `{"remote": false, "local": true}`)
	r = deskJSON(t, "desk", "check", "--json", "--home", home)
	if s := deskRoute(t, r, "screen"); s.Access != deskready.WatchOnly || !strings.Contains(s.Policy, "stop") {
		t.Errorf("a latched stop: screen = %+v", s)
	}
	if p := deskRoute(t, r, "private"); p.State != deskready.Off {
		t.Errorf("a latched stop: private = %+v", p)
	}
}

// A computer plugin that refuses its config at setup offers nothing at all (the SDK sends no capabilities), whatever
// field it refuses: each config the plugin's own _configure refuses leaves every route off, and the ones it accepts
// (falsy values read as the default, numbers clamped, an absolute headless shell) do not.
func TestDeskCheckAConfigThePluginRefusesOffersNothing(t *testing.T) {
	fakeCinnamon(t, "Xvfb", "openbox", "import", "xdotool")
	refused := []string{
		`{"level": "ask", "copilot": "yes"}`,
		`{"level": "ask", "roots": "~"}`,
		`{"level": "ask", "roots": [" "]}`,
		`{"level": "ask", "timeout_s": "30"}`,
		`{"level": "ask", "max_desks": true}`,
		`{"level": "ask", "desk_pids": [512]}`,
		`{"level": "ask", "desk_warm": "1"}`,
		`{"level": "ask", "browser_egress": "direct"}`,
		`{"level": "ask", "desk_egress": "open"}`,
		`{"level": "ask", "browser_headless_shell": "chromium"}`,
		`{"level": "ask", "browser_headless_shell": " auto"}`,
		`{"level": "ask", "browser_headless_shell": null}`,
		`{"level": "ask", "desk_stream_detectors": ["face"]}`,
		`{"level": "ask", "desk_stream_allow_sites": "x"}`,
		`{"level": "ask", "desk_stream_allow_sites": [""]}`,
		`{"level": "ask", "desk_shared_kinds": []}`,
		`{"level": "ask", "desk_shared_kinds": ["robot"]}`,
		`{"level": "ask", "desk_dir": 5}`,
		`{"level": "ask", "browser_profile": ["a"]}`,
		`{"level": "ask", "desk_isolation": "sandbox"}`,
		`{"level": "trusted", "desk_isolation": "sandbox", "copilot": true}`,
		`{"level": "ask", "desk_accessibility": "true"}`,
		`{"level": "ask", "desk_accessibility": 1}`,
		`{"level": "ask", "desk_accessibility": false, "desk_pids": "1"}`,
		`{"level": "trusted", "desk_isolation": "sandbox", "desk_accessibility": true}`,
	}
	for _, c := range refused {
		home := t.TempDir()
		body := `{"plugins": [{"name": "computer", "config": ` + c + `}]}`
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		r := deskJSON(t, "desk", "check", "--json", "--home", home)
		p, s := deskRoute(t, r, "private"), deskRoute(t, r, "screen")
		if r.First != "" || p.State != deskready.Off || s.State != deskready.Off || !strings.Contains(s.Policy, "refuses its config") {
			t.Errorf("%s: first %q, private %+v, screen %+v", c, r.First, p, s)
		}
	}
	accepted := map[string]string{ // config -> the first route
		`{"level": []}`: "screen", // falsy: observe, watch only
		`{"level": {}}`: "screen",
		`{"level": "ask", "timeout_s": 9999, "max_desks": 2.5}`:                                   "private",
		`{"level": "ask", "browser_headless_shell": false, "desk_egress": false}`:                 "private",
		`{"level": "ask", "browser_headless_shell": "/opt/shell", "desk_dir": "", "roots": null}`: "private",
		`{"level": "ask", "desk_stream_allow_sites": null, "desk_stream_detectors": null}`:        "private",
		`{"level": "ask", "desk_shared_kinds": null, "copilot": null, "browser_profile": 0}`:      "private",
		`{"level": "ask", "desk_accessibility": true}`:                                            "private",
	}
	for c, first := range accepted {
		home := t.TempDir()
		body := `{"plugins": [{"name": "computer", "config": ` + c + `}]}`
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if r := deskJSON(t, "desk", "check", "--json", "--home", home); r.First != first {
			t.Errorf("%s: first %q, want %q: %+v", c, r.First, first, r.Routes)
		}
	}
}

// The plugin looks for its programs on the PATH it runs with, and a PATH in its env entries replaces the Link's: the
// check looks there too, so tools only on the plugin's PATH count, and tools only on the Link's do not.
func TestDeskCheckLooksOnThePluginsPath(t *testing.T) {
	bin := t.TempDir()
	for _, n := range []string{"Xvfb", "openbox", "import", "xdotool"} {
		if err := os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "scrot"), []byte("not a program"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(bin, "grim"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(env string) string {
		t.Helper()
		home := t.TempDir()
		body := `{"plugins": [{"name": "computer", "env": ` + env + `, "config": {"level": "ask"}}]}`
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return home
	}
	pathEnv, _ := json.Marshal(map[string]string{"PATH": bin})

	fakeCinnamon(t) // nothing on the Link's own PATH
	r := deskJSON(t, "desk", "check", "--json", "--home", write(string(pathEnv)))
	if p := deskRoute(t, r, "private"); p.Machine != deskready.Ready || p.State != deskready.Ready || p.Capture != "import" {
		t.Errorf("tools on the plugin's PATH: private = %+v", p)
	}

	fakeCinnamon(t, "Xvfb", "openbox", "import", "xdotool", "scrot", "grim") // everything on the Link's PATH
	empty, _ := json.Marshal(map[string]string{"PATH": t.TempDir()})
	r = deskJSON(t, "desk", "check", "--json", "--home", write(string(empty)))
	if p := deskRoute(t, r, "private"); p.Machine != deskready.NeedsSetup || len(p.Install) != 4 {
		t.Errorf("an empty plugin PATH: private = %+v", p)
	}
	only := map[string]string{"PATH": bin, "WAYLAND_DISPLAY": "wayland-1", "XDG_SESSION_TYPE": "wayland", "SWAYSOCK": "/run/sway"}
	sway, _ := json.Marshal(only)
	r = deskJSON(t, "desk", "check", "--json", "--home", write(string(sway)))
	if s := deskRoute(t, r, "screen"); s.Capture != "" || !slices.Contains(s.Install, "grim") {
		t.Errorf("a folder named grim is not a program: screen = %+v", s)
	}
}

// A Link installed as a system service (the installer's --computer) runs its plugin with the service's environment,
// not the shell the check runs in: no session's DISPLAY or WAYLAND_DISPLAY, and systemd's PATH. The check then never
// offers the person's own screen on the strength of this terminal's display, and looks for programs on that PATH.
func TestDeskCheckUnderTheLinkService(t *testing.T) {
	fakeCinnamon(t, "Xvfb", "openbox", "import", "scrot", "xdotool") // this terminal: an X11 Cinnamon session with every tool
	bin := t.TempDir()
	for _, n := range []string{"Xvfb", "openbox", "import"} { // the service's PATH: no xdotool
		if err := os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	oldPath := deskServicePath
	deskServicePath = bin
	t.Cleanup(func() { deskServicePath = oldPath })
	newHome := func(env string) string {
		t.Helper()
		home := filepath.Join(t.TempDir(), "my home")
		if err := os.Mkdir(home, 0o700); err != nil {
			t.Fatal(err)
		}
		body := `{"plugins": [{"name": "computer", "env": ` + env + `, "config": {"level": "ask"}}]}`
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return home
	}
	unit := filepath.Join(t.TempDir(), "openvibe-link.service")
	serviceFor := func(home string) {
		t.Helper()
		// systemd reads a backslash inside quotes as an escape, so a unit names a Windows temp folder with each one doubled.
		quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(home)
		body := "[Service]\nExecStart=/usr/local/bin/openvibe-link \"run\" \"--home\" \"" + quoted + "\"\nUser=you\n"
		if err := os.WriteFile(unit, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		deskServiceUnits = []string{filepath.Join(t.TempDir(), "absent.service"), unit}
	}

	home := newHome(`{}`)
	serviceFor(home)
	r := deskJSON(t, "desk", "check", "--json", "--home", home)
	s, p := deskRoute(t, r, "screen"), deskRoute(t, r, "private")
	if !r.Service || r.Session != "none" || s.State != deskready.Unsupported || s.Access != "" || !strings.Contains(s.Why, "system service") {
		t.Errorf("the service gets no display: session %q, screen %+v", r.Session, s)
	}
	if r.First != "private" || p.State != deskready.NeedsSetup || !slices.Equal(p.Install, []string{"xdotool"}) {
		t.Errorf("the service's PATH has no xdotool: first %q, private %+v", r.First, p)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"desk", "check", "--home", home}, &out, &errb); code != 0 || !strings.Contains(out.String(), "none reaches the Link") {
		t.Errorf("exit %d, text:\n%s", code, out.String())
	}

	home = newHome(`{"DISPLAY": ":0"}`) // the plugin's own env names the display: that is what it sees
	serviceFor(home)
	r = deskJSON(t, "desk", "check", "--json", "--home", home)
	if s := deskRoute(t, r, "screen"); r.Session != "x11" || s.Machine != deskready.NeedsSetup || s.Capture != "import" {
		t.Errorf("a display in the plugin's env: session %q, screen %+v", r.Session, s)
	}

	home = newHome(`{}`)
	serviceFor(filepath.Join(t.TempDir(), "another"))
	r = deskJSON(t, "desk", "check", "--json", "--home", home) // a service with another home is not this Link
	if s := deskRoute(t, r, "screen"); r.Service || s.State != deskready.Ready || s.Input != "xdotool" {
		t.Errorf("a service for another home: %+v", r)
	}

	home = newHome(`{}`) // the installer's unit names no --home: the service reads the default config, as the check does
	t.Setenv(config.EnvHome, home)
	if err := os.WriteFile(unit, []byte("[Service]\nExecStart=/usr/local/bin/openvibe-link \"run\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r = deskJSON(t, "desk", "check", "--json")
	if s := deskRoute(t, r, "screen"); !r.Service || s.State != deskready.Unsupported {
		t.Errorf("the installer's unit: %+v", r)
	}

	deskServiceUnits = []string{t.TempDir()} // a unit the check cannot read counts as this Link's
	r = deskJSON(t, "desk", "check", "--json", "--home", home)
	if s := deskRoute(t, r, "screen"); !r.Service || s.State != deskready.Unsupported {
		t.Errorf("an unreadable unit: %+v", r)
	}
}
