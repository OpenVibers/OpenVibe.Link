package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRestreamKeepsAPlacesKeyOnlyHereReadFromStdin(t *testing.T) {
	dir := t.TempDir()
	const key = "live_fake_0123456789abcdef"
	run := func(stdin string, args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := runWithStdin(append(append([]string{"restream"}, args...), "--home", dir), strings.NewReader(stdin), &out, &errb)
		if strings.Contains(out.String()+errb.String(), key) {
			t.Fatalf("restream %v printed the key:\n%s%s", args, out.String(), errb.String())
		}
		return code, out.String(), errb.String()
	}
	if code, _, _ := run("", "add", "Home Kick", "--platform", "kick", "--server", "rtmps://ingest.example/app", "--key", key); code != 2 {
		t.Fatalf("a key on the command line is refused: %d", code)
	}
	if code, _, errs := run("\n", "add", "Home Kick", "--platform", "kick", "--server", "rtmps://ingest.example/app"); code != 1 || !strings.Contains(errs, "no key on stdin") {
		t.Fatalf("no key on stdin: %d %s", code, errs)
	}
	if code, _, errs := run(key+"\n", "add", "Home Kick", "--server", "rtmps://"+key+"@ingest.example/app"); code != 1 || !strings.Contains(errs, "without the key") {
		t.Fatalf("a key in the address is refused: %d %s", code, errs)
	}
	code, out, errs := run(key+"\n", "add", "Home Kick", "--platform", "kick", "--server", "rtmps://ingest.example/app", "--need", "medium")
	if code != 0 || !strings.Contains(out, "kept only on this machine") {
		t.Fatalf("add: %d %s %s", code, out, errs)
	}
	path := filepath.Join(dir, restreamFile)
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), `"key": "`+key+`"`) {
		t.Fatalf("the key is kept in Link's own store: %v %s", err, raw)
	}
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("the store is 0600, like the Link's other secrets: %o", st.Mode().Perm())
	}
	if code, out, _ = run("", "list"); code != 0 || !strings.Contains(out, "Home Kick") || !strings.Contains(out, "on ") || !strings.Contains(out, "medium") {
		t.Fatalf("list: %d %s", code, out)
	}
	if code, out, _ = run("", "off", "Home Kick"); code != 0 || !strings.Contains(out, "off") {
		t.Fatalf("off: %d %s", code, out)
	}
	if code, out, _ = run("", "list", "--json"); code != 0 || !strings.Contains(out, `"on":false`) || !strings.Contains(out, `"key":"kept here"`) {
		t.Fatalf("list --json after off: %d %s", code, out)
	}
	if code, _, _ = run("", "on", "Nowhere"); code != 1 {
		t.Fatalf("on for a place that is not here: %d", code)
	}
	if code, out, _ = run("", "status"); code != 0 || !strings.Contains(out, "not running") {
		t.Fatalf("status without start: %d %s", code, out)
	}
	b, _ := json.Marshal(map[string]any{"updated_at": time.Now().UTC(), "server": "https://openre.stream",
		"outputs": []map[string]any{{"output_id": "out_1", "name": "Twitch", "state": "retrying", "attempts": 2, "last_error": "the place refused the key"}}})
	_ = os.WriteFile(filepath.Join(dir, restreamStatusFile), b, 0o600)
	if code, out, _ = run("", "status"); code != 0 || !strings.Contains(out, "Twitch") || !strings.Contains(out, "attempt 2: the place refused the key") {
		t.Fatalf("status while start runs: %d %s", code, out)
	}
}
