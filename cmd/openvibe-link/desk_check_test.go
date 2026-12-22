package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
}

func TestDeskCheckIsReadOnlyAndNamesTheRoutes(t *testing.T) {
	fakeCinnamon(t, "Xvfb", "import")
	home := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"desk", "check", "--home", home}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	text := out.String()
	for _, want := range []string{"read-only", "cinnamon (x11, compositor muffin)", "First:    private",
		"private  needs setup", "screen   needs setup", "greeter  off", "sudo apt install openbox xdotool",
		"--computer ask"} {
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
