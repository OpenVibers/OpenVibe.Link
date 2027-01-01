package restream

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func recipeOf(branches string) []byte {
	return []byte(`{"version": 1, "name": "test", "branches": [` + branches + `]}`)
}

func TestParseRefusesInPlainWords(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"version": 2, "name": "x", "branches": []}`, "this recipe is version 2: this Link reads version 1"},
		{`{"version": 1, "name": "x", "branches": [], "keys": {}}`, `unknown field "keys"`},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "blur"}, {"type": "send", "places": ["*"]}]}`)), `there is no block "blur"`},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "crop", "shape": "upright", "width": 5}, {"type": "send", "places": ["*"]}]}`)), `a crop block has no setting "width"`},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "video", "width": 721}, {"type": "send", "places": ["*"]}]}`)), "an even width"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "video", "kbps": "lots"}, {"type": "send", "places": ["*"]}]}`)), "settings are of the wrong kind"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "sound", "gain_db": 40}, {"type": "send", "places": ["*"]}]}`)), "gain_db from -30 to 20"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "delay", "seconds": 0}, {"type": "send", "places": ["*"]}]}`)), "seconds from 1 to 600"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "record", "name": "../etc/x"}]}`)), "a name of 1 to 40 letters"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "record", "name": "/tmp/x"}]}`)), "a name of 1 to 40 letters"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "picture", "picture": "../../secret.png"}, {"type": "send", "places": ["*"]}]}`)), "in Link's recordings folder (no folders)"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "text", "text": "hi:x=1,movie=/etc/passwd"}, {"type": "send", "places": ["*"]}]}`)), "1 to 80 letters"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "record", "name": "x", "format": "srt"}]}`)), "SRT is a way to send to a place, not a file"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "captions"}, {"type": "send", "places": ["*"]}]}`)), "captions made here come later"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "chat"}, {"type": "send", "places": ["*"]}]}`)), "the one chat on top comes later"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "send", "places": ["rtmp://evil.example/live"]}]}`)), "places by their names"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "crop", "shape": "upright"}]}`)), "a branch ends with record or send"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "send", "places": ["*"]}, {"type": "crop", "shape": "upright"}]}`)), "the crop block comes before record and send"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "pass"}, {"type": "crop", "shape": "square"}, {"type": "send", "places": ["*"]}]}`)), "pass keeps the picture as it is"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "crop", "shape": "square"}, {"type": "crop", "shape": "upright"}, {"type": "send", "places": ["*"]}]}`)), "a branch has one crop block"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "pass"}, {"type": "send", "places": ["*"]}]}, {"name": "a", "blocks": [{"type": "pass"}, {"type": "send", "places": ["*"]}]}`)), "each branch needs a name of its own"},
		{string(recipeOf(`{"name": "wide", "blocks": [{"type": "pass"}, {"type": "record", "name": "stream"}]}, {"name": "up", "blocks": [{"type": "crop", "shape": "upright"}, {"type": "record", "name": "stream", "format": "mkv"}]}`)), "branch up, block 2: branch wide already records stream as mkv: give each recording a name of its own"},
		{string(recipeOf(`{"name": "a", "blocks": [{"type": "pass"}, {"type": "record", "name": "x", "format": "ts"}, {"type": "record", "name": "x", "format": "ts"}]}`)), "branch a, block 3: branch a already records x as ts"},
	} {
		_, err := Parse([]byte(c.in), FromWeb, Machine{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s\n  got %v, want %q", c.in, err, c.want)
		}
	}
}

// TestRecordingsAreFilesOfTheirOwn: the same name in two formats is two files, so both are kept.
func TestRecordingsAreFilesOfTheirOwn(t *testing.T) {
	if _, err := Parse(recipeOf(`{"name": "wide", "blocks": [{"type": "pass"}, {"type": "record", "name": "stream"}]}, {"name": "up", "blocks": [{"type": "crop", "shape": "upright"}, {"type": "record", "name": "stream", "format": "mp4"}]}`), FromWeb, Machine{}); err != nil {
		t.Fatal(err)
	}
}

// TestOwnCommandOnlyHere: an own command comes only from Link's panel or config on this machine, and never runs on
// an official or a lent machine. Every other way in is refused.
func TestOwnCommandOnlyHere(t *testing.T) {
	in := recipeOf(`{"name": "a", "blocks": [{"type": "own", "filter": "hflip,eq=contrast=1.2"}, {"type": "send", "places": ["*"]}]}`)
	for _, c := range []struct {
		from From
		m    Machine
		want string
	}{
		{FromWeb, Machine{}, "never sent from the web"},
		{FromShared, Machine{}, "a shared recipe holds blocks only"},
		{FromHere, Machine{Official: true}, "one of OpenVibe's machines"},
		{FromHere, Machine{Lent: true}, "this machine is lent"},
		{FromWeb, Machine{Official: true, Lent: true}, "never sent from the web"},
	} {
		if _, err := Parse(in, c.from, c.m); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("from %d on %+v: got %v, want %q", c.from, c.m, err, c.want)
		}
	}
	r, err := Parse(in, FromHere, Machine{})
	if err != nil || r.Branches[0].Blocks[0].Filter != "hflip,eq=contrast=1.2" {
		t.Fatalf("own command here: %v %+v", err, r)
	}
	if _, err := Parse(recipeOf(`{"name": "a", "blocks": [{"type": "own", "filter": "null[x];movie=/etc/passwd"}, {"type": "send", "places": ["*"]}]}`), FromHere, Machine{}); err == nil {
		t.Fatal("an own command with its own graph labels was taken")
	}
}

func TestReadyRecipes(t *testing.T) {
	var names []string
	for _, r := range Ready() {
		names = append(names, r.Name)
	}
	if want := []string{"Everywhere as it is", "Wide and upright", "Keep a copy on my disk", "Low data"}; !slices.Equal(names, want) {
		t.Fatalf("ready recipes %v, want %v", names, want)
	}
}

// TestDocsListEveryBlock keeps the schema table in docs/restream.md and the parser the same.
func TestDocsListEveryBlock(t *testing.T) {
	doc, err := os.ReadFile("../../docs/restream.md")
	if err != nil {
		t.Fatal(err)
	}
	for typ, fields := range blockFields {
		row := regexp.MustCompile("(?m)^\\| `" + typ + "` \\|.*$").Find(doc)
		if row == nil {
			t.Errorf("docs/restream.md has no row for block %q", typ)
			continue
		}
		for _, f := range fields {
			if !strings.Contains(string(row), "`"+f+"`") {
				t.Errorf("docs/restream.md: block %q's row does not name %q", typ, f)
			}
		}
	}
}
