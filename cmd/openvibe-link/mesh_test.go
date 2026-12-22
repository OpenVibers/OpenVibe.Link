package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `openvibe-link mesh preview` shows the name and addresses a private network on the owner's domain would give this
// machine, refuses a domain no one can own, and writes nothing to the Link's home.
func TestMeshPreview(t *testing.T) {
	old := meshLAN
	meshLAN = func() []string { return []string{"192.168.1.20", "fd12::5"} }
	t.Cleanup(func() { meshLAN = old })
	home := filepath.Join(t.TempDir(), "home")

	out, errOut, code := cli(t, "mesh", "preview", "--domain", "Home.Ada-Home.net", "--name", "Dell Laptop", "--home", home)
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"Preview only: nothing was set up", "dell-laptop.home.ada-home.net", "192.168.1.20, fd12::5", "_openvibe.home.ada-home.net", "approve"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the preview does not say %q:\n%s", want, out)
		}
	}

	out, _, code = cli(t, "mesh", "preview", "--domain", "ada-home.net", "--name", "nas", "--json", "--home", home)
	var p struct {
		Host      string   `json:"host"`
		Addresses []string `json:"addresses"`
		Changed   *bool    `json:"changed"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &p) != nil || p.Host != "nas.ada-home.net" || len(p.Addresses) != 2 || p.Changed == nil || *p.Changed {
		t.Fatalf("json: code %d %s", code, out)
	}

	if _, errOut, code := cli(t, "mesh", "preview", "--domain", "nas.local", "--name", "nas", "--home", home); code != 1 || !strings.Contains(errOut, ".local") {
		t.Fatalf("a reserved ending: code %d %s", code, errOut)
	}
	if _, errOut, code := cli(t, "mesh", "preview", "--name", "nas", "--home", home); code != 1 || !strings.Contains(errOut, "--domain") {
		t.Fatalf("no domain: code %d %s", code, errOut)
	}
	if _, errOut, code := cli(t, "mesh", "join", "--domain", "ada-home.net", "--home", home); code != 2 || !strings.Contains(errOut, "usage: openvibe-link mesh preview") {
		t.Fatalf("another subcommand: code %d %s", code, errOut)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("the preview wrote to the Link's home: %v", err)
	}
	if out, _, _ := cli(t, "help"); !strings.Contains(out, "openvibe-link mesh preview --domain") {
		t.Fatal("the help does not list mesh preview")
	}
}
