package mesh

import (
	"strings"
	"testing"
)

type pair struct{ in, want string }

func TestDomainTakesOnlyANameSomeoneCanOwn(t *testing.T) {
	for _, c := range []pair{
		{"ada-home.net", "ada-home.net"},
		{" Home.Ada-Home.NET. ", "home.ada-home.net"},
		{"lab.xn--bcher-kva.de", "lab.xn--bcher-kva.de"},
		{"robots.ada.co.uk", "robots.ada.co.uk"},
		{"openvibes-fan-club.org", "openvibes-fan-club.org"},
		{"ada.github.io", "ada.github.io"},
		{"nas.xn--80aswg.xn--p1ai", "nas.xn--80aswg.xn--p1ai"},
	} {
		got, err := Domain(c.in)
		if err != nil || got != c.want {
			t.Errorf("Domain(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, c := range []pair{
		{"", "name a domain"},
		{"net", "only an ending"},
		{"192.168.1.20", "is an address"},
		{"fd00::1", "is an address"},
		{"nas.local", "ending in .local"},
		{"home.arpa", "ending in .arpa"},
		{"office.internal", "ending in .internal"},
		{"printer.lan", "ending in .lan"},
		{"my.example.com", "kept for examples"},
		{"ada.openvibe.link", "OpenVibe's"},
		{"openvibe.network", "OpenVibe's"},
		{"x.openre.stream", "OpenVibe's"},
		{"a..b.net", "empty part"},
		{"-ada.net", "hyphen"},
		{"ada_home.net", "letters, digits and hyphens"},
		{"b\u00fccher.de", "xn-- form"},
		{"host.123", "ends in a number"},
		// A public suffix is where names are registered, not a name anyone owns.
		{"co.uk", "public suffix"},
		{"github.io", "public suffix"},
		// An ending no registry runs.
		{"nas.homelab", "registered top-level domain"},
		{"host.1a", "registered top-level domain"},
		// Hyphens in the third and fourth places belong to xn-- names, and an xn-- label must really be one.
		{"ab--cd.net", "third and fourth"},
		{"xn--a.net", "not a valid xn-- name"},
		{"lab.xn--a.de", "not a valid xn-- name"},
		{strings.Repeat("a", 64) + ".net", "longer than 63"},
		{strings.Repeat("abcdefghi.", 19) + "net", "too long"},
	} {
		if got, err := Domain(c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Domain(%q) = %q, %v; want an error with %q", c.in, got, err, c.want)
		}
	}
}

func TestLabelMakesOneDNSLabel(t *testing.T) {
	for _, c := range []pair{
		{"dell", "dell"},
		{"Ada's MacBook.local", "ada-s-macbook"},
		{"  RPI-4  ", "rpi-4"},
		{"--build__box--", "build-box"},
		{strings.Repeat("z", 70), strings.Repeat("z", 63)},
	} {
		if got, err := Label(c.in); err != nil || got != c.want {
			t.Errorf("Label(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"", ".local", "\U0001F4BB"} {
		if _, err := Label(in); err == nil {
			t.Errorf("Label(%q) should fail", in)
		}
	}
}

func TestPlanNamesThisMachineAndChangesNothing(t *testing.T) {
	lan := []string{"192.168.1.20", "fd12::5"}
	p, err := Plan("Home.Ada-Home.net", "Dell Laptop", lan)
	if err != nil {
		t.Fatal(err)
	}
	if p.Domain != "home.ada-home.net" || p.Host != "dell-laptop.home.ada-home.net" || p.Proof != "_openvibe.home.ada-home.net" || p.Changed {
		t.Fatalf("plan: %+v", p)
	}
	if want := (Status{Ownership: "unverified", Name: "unverified", Addresses: "unverified", Approval: "unverified", Reachability: "unverified"}); p.Status != want {
		t.Fatalf("a preview claims something was checked: %+v", p.Status)
	}
	if len(p.Addresses) != 2 || p.Addresses[0] != "192.168.1.20" || p.Addresses[1] != "fd12::5" {
		t.Fatalf("addresses: %v", p.Addresses)
	}
	lan[0] = "10.0.0.9"
	if p.Addresses[0] != "192.168.1.20" {
		t.Fatal("the preview shares the caller's list")
	}
	if p, err := Plan("ada-home.net", "nas", nil); err != nil || p.Addresses == nil || len(p.Addresses) != 0 {
		t.Fatalf("no addresses: %+v %v", p, err)
	}
	if _, err := Plan("nas.local", "nas", nil); err == nil {
		t.Fatal("a reserved ending was planned")
	}
	if _, err := Plan("ada-home.net", "...", nil); err == nil {
		t.Fatal("a machine with no usable name was planned")
	}
}
