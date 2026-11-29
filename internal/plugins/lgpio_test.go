package plugins

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWithLgpioDirGivesEachPluginItsOwnWritableFolder(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	env := withLgpioDir([]string{"A=1"}, "adeept_adr036")
	var dir string
	for _, e := range env {
		if strings.HasPrefix(e, "LG_WD=") {
			dir = strings.TrimPrefix(e, "LG_WD=")
		}
	}
	if dir == "" {
		t.Fatalf("no LG_WD in %v", env)
	}
	if filepath.Base(dir) != "adeept_adr036" {
		t.Fatalf("folder %q is not the plugin's own", dir)
	}
	if err := os.WriteFile(filepath.Join(dir, ".lgd-nfy0"), nil, 0o600); err != nil {
		t.Fatalf("lgpio could not write its pipe file: %v", err)
	}
	for _, name := range []string{"../evil/x", "..", ""} {
		got := strings.TrimPrefix(withLgpioDir(nil, name)[0], "LG_WD=")
		if filepath.Dir(got) != filepath.Join(os.TempDir(), "openvibe-link-lgpio") || strings.HasPrefix(filepath.Base(got), ".") {
			t.Fatalf("%q: the folder %q is not a plain child of the lgpio folder", name, got)
		}
	}
}

func TestWithLgpioDirKeepsAnLGWDTheSpecSets(t *testing.T) {
	env := withLgpioDir([]string{"LG_WD=/srv/mine"}, "x")
	if len(env) != 1 || env[0] != "LG_WD=/srv/mine" {
		t.Fatalf("a set LG_WD was changed: %v", env)
	}
}
