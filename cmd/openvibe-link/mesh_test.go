package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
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

// For a listed machine with no current grant the preview prints the `access request` command that would ask its owner
// for one, and never runs it: the only call it makes is the `machines` read. A machine with a grant gets no command, an
// id a shell would not read as one plain word gets none, and the printed command is one the CLI accepts as written.
func TestMeshPreviewNamesTheGrantAMachineWithNoneWouldNeed(t *testing.T) {
	var calls []string
	g := reviewSocket(t, func(r localctl.Request) localctl.Response {
		calls = append(calls, r.Cmd+" "+r.ID)
		return localctl.Response{OK: true, Data: json.RawMessage(`{"self":"lnk_self0001","machines":[
			{"id":"lnk_nas00001","name":"NAS","online":true},
			{"id":"lnk_desk0001","name":"Desktop","online":false},
			{"id":"lnk_pi;rm -rf ~","name":"Pi","online":false}],
			"grants":[
			{"id":"grt_out","from_principal":"lnk_self0001","to_principal":"lnk_nas00001","scopes":["send"],"expires_at":null}]}`)}
	})
	var out bytes.Buffer
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), false, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	want := "  desktop.home.ada.net  Desktop, offline when Network last saw it\n" +
		"    no current grant: it would not connect to this machine\n" +
		"    to ask its owner for one (printed, not run): openvibe-link access request lnk_desk0001 --scope agent,send --for 1h\n"
	if !strings.Contains(text, want) {
		t.Fatalf("the preview does not name the grant Desktop would need:\n%s", text)
	}
	if n := strings.Count(text, "access request"); n != 1 {
		t.Fatalf("want one command (Desktop's), got %d:\n%s", n, text)
	}
	if strings.Contains(text, "lnk_pi") || strings.Contains(text, "rm -rf") {
		t.Fatalf("a command was built from an unsafe id:\n%s", text)
	}
	if len(calls) != 1 || calls[0] != "access machines" {
		t.Fatalf("the preview ran more than the read: %v", calls)
	}

	out.Reset()
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), true, &out); err != nil {
		t.Fatal(err)
	}
	var p struct {
		Machines []struct {
			ID  string `json:"id"`
			Ask string `json:"ask"`
		} `json:"machines"`
	}
	if json.Unmarshal(out.Bytes(), &p) != nil || len(p.Machines) != 3 {
		t.Fatalf("json: %s", out.String())
	}
	asks := map[string]string{}
	for _, m := range p.Machines {
		asks[m.ID] = m.Ask
	}
	if asks["lnk_desk0001"] != "openvibe-link access request lnk_desk0001 --scope agent,send --for 1h" || asks["lnk_nas00001"] != "" || asks["lnk_pi;rm -rf ~"] != "" {
		t.Fatalf("json asks: %v", asks)
	}

	// The printed command, run as written, asks for exactly that: Desktop, agent and send, one hour.
	var sent map[string]any
	ask := reviewSocket(t, func(r localctl.Request) localctl.Response {
		switch r.ID {
		case "request":
			_ = json.Unmarshal(r.Data, &sent)
			return localctl.Response{OK: true, Data: json.RawMessage(`{"request":{"id":"req_12345678","status":"pending"}}`)}
		case "list":
			return localctl.Response{OK: true, Data: json.RawMessage(`{"requests":{"requests":[{"id":"req_12345678","status":"denied"}]},"grants":{"grants":[]}}`)}
		}
		return localctl.Response{Error: "unexpected"}
	})
	args := strings.Fields(asks["lnk_desk0001"])
	if args[0] != "openvibe-link" {
		t.Fatalf("not a Link command: %v", args)
	}
	if o, e, code := cli(t, append(args[1:], "--home", filepath.Dir(ask.paths.SocketPath()))...); code != 0 || !strings.Contains(o, "Asked lnk_desk0001 for:") {
		t.Fatalf("the printed command: code %d\n%s\n%s", code, o, e)
	}
	scopes, _ := sent["scopes"].([]any)
	if sent["machine"] != "lnk_desk0001" || len(scopes) != 2 || scopes[0] != "agent" || scopes[1] != "send" || sent["duration_seconds"] != float64(3600) {
		t.Fatalf("the printed command asked for %v", sent)
	}

	// Without this machine's own id no grant can be placed, so "none" is not known: no command is proposed.
	g = reviewSocket(t, func(localctl.Request) localctl.Response {
		return localctl.Response{OK: true, Data: json.RawMessage(`{"self":"","machines":[{"id":"lnk_desk0001","name":"Desktop"}],"grants":[]}`)}
	})
	out.Reset()
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), false, &out); err != nil || strings.Contains(out.String(), "access request") {
		t.Fatalf("a command without this machine's id: %v\n%s", err, out.String())
	}
}

// Network lists only a machine's newest 100 grants. From a full list the preview does not say a machine with none in
// it "would not connect", and proposes no request for it: an older grant that is still current may be missing.
func TestMeshPreviewDoesNotReadACutGrantListAsNone(t *testing.T) {
	var grants []string
	for i := 0; i < 100; i++ {
		grants = append(grants, `{"id":"grt_ended","from_principal":"lnk_self0001","to_principal":"lnk_nas00001","scopes":["send"],"expires_at":"2026-12-01T00:00:00Z"}`)
	}
	g := reviewSocket(t, func(localctl.Request) localctl.Response {
		return localctl.Response{OK: true, Data: json.RawMessage(`{"self":"lnk_self0001","machines":[{"id":"lnk_desk0001","name":"Desktop"}],"grants":[` + strings.Join(grants, ",") + `]}`)}
	})
	var out bytes.Buffer
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), false, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if strings.Contains(text, "it would not connect") || strings.Contains(text, "access request") ||
		!strings.Contains(text, "    no current grant among the 100 newest Network listed; an older one may still connect it\n") {
		t.Fatalf("a cut grant list read as none:\n%s", text)
	}
	out.Reset()
	if err := cmdMeshPreview("home.ada.net", "Dell Laptop", nil, meshLister(g), true, &out); err != nil {
		t.Fatal(err)
	}
	var p struct {
		GrantsCut bool `json:"grants_cut"`
		Machines  []struct {
			Ask string `json:"ask"`
		} `json:"machines"`
	}
	if json.Unmarshal(out.Bytes(), &p) != nil || !p.GrantsCut || len(p.Machines) != 1 || p.Machines[0].Ask != "" {
		t.Fatalf("json: %s", out.String())
	}
}
