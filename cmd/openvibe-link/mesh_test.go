package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/mesh"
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
	for _, want := range []string{"Preview only: nothing was set up and nothing was checked", "Your other machines: not listed (start OpenVibe Link", "dell-laptop.home.ada-home.net", "192.168.1.20, fd12::5", "_openvibe.home.ada-home.net", "approve"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the preview does not say %q:\n%s", want, out)
		}
	}
	// Every claim is labelled unverified on its own line: the domain's ownership, the name, the addresses, approval
	// and reachability. Nothing says who reaches the machine as if it were so.
	for _, line := range []string{"Ownership", "This machine", "Addresses", "Approval", "Reachability"} {
		found := false
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), line+" ") {
				found = true
				if !strings.Contains(l, "unverified") {
					t.Fatalf("the %s line is not labelled unverified: %q", line, l)
				}
			}
		}
		if !found {
			t.Fatalf("the preview has no %s line:\n%s", line, out)
		}
	}
	if strings.Contains(out, "Reached by") {
		t.Fatalf("the preview states who reaches the machine as a fact:\n%s", out)
	}

	out, _, code = cli(t, "mesh", "preview", "--domain", "ada-home.net", "--name", "nas", "--json", "--home", home)
	var p struct {
		Host      string            `json:"host"`
		Addresses []string          `json:"addresses"`
		Changed   *bool             `json:"changed"`
		Unlisted  string            `json:"machines_unlisted"`
		Status    map[string]string `json:"status"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &p) != nil || p.Host != "nas.ada-home.net" || len(p.Addresses) != 2 || p.Changed == nil || *p.Changed || p.Unlisted == "" {
		t.Fatalf("json: code %d %s", code, out)
	}
	for _, k := range []string{"ownership", "name", "addresses", "approval", "reachability"} {
		if p.Status[k] != "unverified" {
			t.Fatalf("json: %s is %q, not unverified: %s", k, p.Status[k], out)
		}
	}
	if _, errOut, code := cli(t, "mesh", "preview", "--domain", "co.uk", "--name", "nas", "--home", home); code != 1 || !strings.Contains(errOut, "public suffix") {
		t.Fatalf("a public suffix: code %d %s", code, errOut)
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

// With the Link running, the preview lists the owner's other machines and says which current grants would connect each
// to this one, and which would not connect at all. It only reads: the one call it makes is the `machines` read.
func TestMeshPreviewListsMachinesAndGrants(t *testing.T) {
	soon := time.Now().Add(2*time.Hour + 10*time.Second).UTC().Format(time.RFC3339)
	var calls []string
	g := reviewSocket(t, func(r localctl.Request) localctl.Response {
		calls = append(calls, r.Cmd+" "+r.ID)
		if r.Cmd != localctl.CmdAccess || r.ID != "machines" {
			return localctl.Response{Error: "unexpected"}
		}
		return localctl.Response{OK: true, Data: json.RawMessage(`{"self":"lnk_self0001","machines":[
			{"id":"lnk_self0001","name":"Dell Laptop","online":true},
			{"id":"lnk_nas00001","name":"NAS","online":true},
			{"id":"lnk_desk0001","name":"Desktop","online":false}],
			"grants":[
			{"id":"grt_out","from_principal":"lnk_self0001","to_principal":"lnk_nas00001","scopes":["send","agent"],"expires_at":null},
			{"id":"grt_in","from_principal":"lnk_nas00001","to_principal":"lnk_self0001","scopes":["screen"],"expires_at":"` + soon + `"},
			{"id":"grt_gone","from_principal":"lnk_self0001","to_principal":"lnk_desk0001","scopes":["desk"],"expires_at":null,"revoked_at":"2026-12-01T00:00:00Z"}]}`)}
	})
	lan := []string{"192.168.1.20"}
	var out bytes.Buffer
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", lan, meshLister(g), false, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"Your other machines (unverified: nothing was tried; a grant is what would connect them):",
		"  desktop.home.ada.net  Desktop, offline when Network last saw it\n    no current grant: it would not connect to this machine\n",
		"  nas.home.ada.net  NAS, online when Network last saw it\n",
		"    this machine may: send it files, message its agents · until you take it back · grt_out\n",
		"    NAS may: watch its screen · 2h 0m left · grt_in\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the preview does not say %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "grt_gone") || strings.Contains(text, "dell-laptop.home.ada.net  Dell Laptop") {
		t.Fatalf("a revoked grant or this machine listed as another:\n%s", text)
	}

	out.Reset()
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", lan, meshLister(g), true, &out); err != nil {
		t.Fatal(err)
	}
	var p struct {
		Machines []struct {
			Host   string `json:"host"`
			Grants []struct {
				ID        string `json:"id"`
				Direction string `json:"direction"`
			} `json:"grants"`
			Reachability string `json:"reachability"`
		} `json:"machines"`
		Changed bool `json:"changed"`
	}
	if json.Unmarshal(out.Bytes(), &p) != nil || p.Changed || len(p.Machines) != 2 || p.Machines[1].Host != "nas.home.ada.net" ||
		len(p.Machines[1].Grants) != 2 || p.Machines[1].Grants[1].Direction != "in" || p.Machines[0].Reachability != "unverified" {
		t.Fatalf("json: %s", out.String())
	}
	if len(calls) != 2 || calls[0] != "access machines" || calls[1] != "access machines" {
		t.Fatalf("the preview asked the Link for more than the read: %v", calls)
	}

	// The Link's own refusal is shown as it is, and the rest of the preview still prints.
	g = reviewSocket(t, func(localctl.Request) localctl.Response {
		return localctl.Response{Error: "pair this machine through OpenVibe.Network first"}
	})
	out.Reset()
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", lan, meshLister(g), false, &out); err != nil ||
		!strings.Contains(out.String(), "Your other machines: not listed (pair this machine through OpenVibe.Network first).") ||
		!strings.Contains(out.String(), "dell-laptop.home.ada.net") {
		t.Fatalf("refusal: %v\n%s", err, out.String())
	}
}

// Network lists only the machines with a Link Send key. A current grant with a machine it left out still connects that
// machine to this one, so the preview shows it by id (and never says nothing else is there); a revoked one stays out.
func TestMeshPreviewShowsAGrantWithAMachineNotListed(t *testing.T) {
	g := reviewSocket(t, func(localctl.Request) localctl.Response {
		return localctl.Response{OK: true, Data: json.RawMessage(`{"self":"lnk_self0001","machines":[],"grants":[
			{"id":"grt_pi","from_principal":"lnk_pi000001","to_principal":"lnk_self0001","scopes":["computer"],"expires_at":null},
			{"id":"grt_gone","from_principal":"lnk_self0001","to_principal":"lnk_old00001","scopes":["send"],"expires_at":null,"revoked_at":"2026-12-01T00:00:00Z"}]}`)}
	})
	var out bytes.Buffer
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), false, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"  lnk_pi000001  not on Network's list of your machines (no Link Send key, or another person's), but a current grant connects it\n",
		"    that machine may: control it · until you take it back · grt_pi\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the preview does not say %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "none listed") || strings.Contains(text, "none paired") || strings.Contains(text, "lnk_old00001") {
		t.Fatalf("a grant that connects this machine hidden, or a revoked one shown:\n%s", text)
	}

	// With no machine and no current grant it says just that.
	g = reviewSocket(t, func(localctl.Request) localctl.Response {
		return localctl.Response{OK: true, Data: json.RawMessage(`{"self":"lnk_self0001","machines":[],"grants":[]}`)}
	})
	out.Reset()
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), false, &out); err != nil ||
		!strings.Contains(out.String(), "Your other machines: none listed besides this one, and no current grant connects this machine to another.") {
		t.Fatalf("none: %v\n%s", err, out.String())
	}
}

// Network lists only the newest mesh.GrantListCap grants with this machine, revoked ones too. One permanent Send grant
// followed by 100 revoked ones leaves the permanent one out of its list: the preview must not then tell the owner that
// no current grant connects the peer, in text or in JSON.
func TestMeshPreviewSaysACappedGrantListMayBeIncomplete(t *testing.T) {
	var revoked []string
	for i := 0; i < mesh.GrantListCap; i++ {
		revoked = append(revoked, `{"id":"grt_`+strconv.Itoa(i)+`","from_principal":"lnk_self0001","to_principal":"lnk_nas00001","scopes":["send"],"expires_at":null,"revoked_at":"2026-12-01T00:00:00Z"}`)
	}
	for _, marked := range []string{`,"grants_incomplete":true`, ``} {
		// marked: as the running Link sends it; unmarked: an answer without the mark still holds Network's whole cap.
		g := reviewSocket(t, func(localctl.Request) localctl.Response {
			return localctl.Response{OK: true, Data: json.RawMessage(`{"self":"lnk_self0001","machines":[{"id":"lnk_nas00001","name":"NAS","online":true}],"grants":[` +
				strings.Join(revoked, ",") + `]` + marked + `}`)}
		})
		var out bytes.Buffer
		if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), false, &out); err != nil {
			t.Fatal(err)
		}
		text := out.String()
		for _, want := range []string{
			"  The grants below may be incomplete: Network listed only its 100 newest grants with this machine, so an older current grant may be missing.\n",
			"  nas.home.ada.net  NAS, online when Network last saw it\n    no current grant among those Network listed; an older one may still connect it\n",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("%q: the preview does not say %q:\n%s", marked, want, text)
			}
		}
		if strings.Contains(text, "no current grant: it would not connect") {
			t.Fatalf("%q: a capped list read as no grant:\n%s", marked, text)
		}
		out.Reset()
		if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), true, &out); err != nil {
			t.Fatal(err)
		}
		var p struct {
			Incomplete *bool `json:"grants_incomplete"`
			Machines   []struct {
				Grants     []json.RawMessage `json:"grants"`
				Incomplete *bool             `json:"grants_incomplete"`
			} `json:"machines"`
		}
		if json.Unmarshal(out.Bytes(), &p) != nil || p.Incomplete == nil || !*p.Incomplete || len(p.Machines) != 1 ||
			len(p.Machines[0].Grants) != 0 || p.Machines[0].Incomplete == nil || !*p.Machines[0].Incomplete {
			t.Fatalf("%q: json: %s", marked, out.String())
		}
	}

	// With no other machine listed either, it still does not say that nothing connects this machine.
	g := reviewSocket(t, func(localctl.Request) localctl.Response {
		return localctl.Response{OK: true, Data: json.RawMessage(`{"self":"lnk_self0001","machines":[],"grants":[` + strings.Join(revoked, ",") + `],"grants_incomplete":true}`)}
	})
	var out bytes.Buffer
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), false, &out); err != nil ||
		!strings.Contains(out.String(), "none listed besides this one, and no current grant among those listed (Network listed only its 100 newest") ||
		strings.Contains(out.String(), "no current grant connects this machine to another") {
		t.Fatalf("none listed, capped: %v\n%s", err, out.String())
	}

	// Below the cap the list is all Network has: the preview says so plainly, and JSON says complete.
	g = reviewSocket(t, func(localctl.Request) localctl.Response {
		return localctl.Response{OK: true, Data: json.RawMessage(`{"self":"lnk_self0001","machines":[{"id":"lnk_nas00001","name":"NAS"}],"grants":[` +
			strings.Join(revoked[:mesh.GrantListCap-1], ",") + `],"grants_incomplete":false}`)}
	})
	out.Reset()
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), false, &out); err != nil ||
		!strings.Contains(out.String(), "    no current grant: it would not connect to this machine\n") || strings.Contains(out.String(), "incomplete") {
		t.Fatalf("below the cap: %v\n%s", err, out.String())
	}
}

// A running Link that takes the request and gives no answer in time (OpenVibe.Network slow) is not a Link that is not
// running: the preview says to try again, not to start Link. With no Link at all it still says to start it.
func TestMeshPreviewTellsASlowLinkFromNoLink(t *testing.T) {
	g := &globals{paths: config.HomePaths(shortHome(t))}
	if err := os.MkdirAll(filepath.Dir(g.paths.SocketPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), false, &out); err != nil ||
		!strings.Contains(out.String(), "Your other machines: not listed (start OpenVibe Link on this machine") {
		t.Fatalf("no Link: %v\n%s", err, out.String())
	}

	ln, err := net.Listen("unix", g.paths.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			// Read the request, then close without an answer: what a caller sees when the socket's deadline passes.
			var req localctl.Request
			_ = json.NewDecoder(c).Decode(&req)
			c.Close()
		}
	}()
	out.Reset()
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), false, &out); err != nil ||
		!strings.Contains(out.String(), "Your other machines: not listed (the running Link did not answer in time; OpenVibe.Network may be slow, try again).") ||
		strings.Contains(out.String(), "start OpenVibe Link") || !strings.Contains(out.String(), "dell-laptop.home.ada.net") {
		t.Fatalf("a Link that did not answer: %v\n%s", err, out.String())
	}
}
