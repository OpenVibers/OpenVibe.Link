package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestreamRecipeCommand(t *testing.T) {
	home := t.TempDir()
	do := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := run(append(append([]string{"restream", "recipe"}, args...), "--home", home), &out, &errb)
		return code, out.String(), errb.String()
	}
	if code, out, _ := do("list"); code != 0 || !strings.Contains(out, "Everywhere as it is (1 branch)\nWide and upright (2 branches)\nKeep a copy on my disk (1 branch)\nLow data (1 branch)\n") {
		t.Fatalf("list: %d %q", code, out)
	}
	if code, out, _ := do("show", "wide-and-upright", "--places", "Twitch,TikTok"); code != 0 ||
		!strings.Contains(out, "  wide: pass · send Twitch: 1% of a core, 6.0 Mbit/s up\n") ||
		!strings.Contains(out, "  upright: crop: 2% of a core · video: 3% of a core · encode libx264: 100% of a core · send TikTok: 1% of a core, 3.2 Mbit/s up\n") {
		t.Fatalf("show: %d %q", code, out)
	}
	own := filepath.Join(home, "mine.json")
	if err := os.WriteFile(own, []byte(`{"version": 1, "name": "mine", "branches": [{"name": "a", "blocks": [{"type": "own", "filter": "hflip"}, {"type": "send", "places": ["*"]}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := do("check", own); code != 0 || !strings.Contains(out, "own: 10% of a core") ||
		!strings.Contains(out, "  note: the own command is allowed here as on a machine of your own: Link cannot tell yet whether this is one of OpenVibe's machines") {
		t.Fatalf("own command on one's own machine: %d %q %q", code, out, errs)
	}
	if code, out, _ := do("check", own, "--json"); code != 0 || !strings.Contains(out, "Link cannot tell yet whether this is one of OpenVibe's machines") {
		t.Fatalf("own command, --json: %d %q", code, out)
	}
	if code, out, _ := do("show", "wide-and-upright"); code != 0 || strings.Contains(out, "own command") {
		t.Fatalf("a recipe without an own command says nothing of it: %d %q", code, out)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"party_pool": {"enabled": true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := do("check", own); code != 1 || !strings.Contains(errs, "this machine is lent to other people: it runs no own command") {
		t.Fatalf("own command on a machine in OpenVibe's party pool: %d %q", code, errs)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"worker": {"serve_others": true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := do("check", own); code != 1 || !strings.Contains(errs, "this machine is lent to other people: it runs no own command") {
		t.Fatalf("own command on a lent machine: %d %q", code, errs)
	}
	if code, _, errs := do("show", "nothing"); code != 1 || !strings.Contains(errs, `there is no ready recipe "nothing"`) {
		t.Fatalf("show nothing: %d %q", code, errs)
	}
}

// TestRestreamUsageNamesRecipes: `openvibe-link restream` alone prints restream's usage, and it names recipe beside
// add and start, so a person who asks restream what it does also finds the command that only looks.
func TestRestreamUsageNamesRecipes(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"restream"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "openvibe-link restream add <NAME>") ||
		!strings.Contains(errb.String(), "openvibe-link restream recipe list|show <name>|check <file.json>") {
		t.Fatalf("restream usage: %d %q", code, errb.String())
	}
}
