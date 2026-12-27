// Package mesh previews a private network on a domain the owner holds (plan item 167: explore a hosted private
// network with tenant-owned domains and approved connectivity, for agents and personal use).
//
// It only reads. The domain is checked as text, the machine's name comes from its hostname (or --name) and its
// addresses from its own networks (specs.LAN). Nothing is sent, no name is published, no tunnel, route or DNS record is
// made, and no other device is touched. The design it explores is in docs/private-network.md.
package mesh

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// Unverified is the only state a preview gives anything it proposes.
const Unverified = "unverified"

// Preview is what a private network on the owner's domain would give this machine: the domain (lower case, no
// trailing dot), the TXT name Network would check to see the owner holds it, this machine's proposed name on it, and
// the addresses read from this machine's own networks. None of it is checked: Status marks every claim unverified.
// Machines is the owner's other paired machines and the grants that would connect each to this one, when the running
// Link could list them; Unlisted says why not otherwise. GrantsIncomplete says Network's grant list was capped, so a
// current grant may be missing from Machines. Changed is always false: a preview sets nothing up.
type Preview struct {
	Domain           string   `json:"domain"`
	Proof            string   `json:"proof"`
	Host             string   `json:"host"`
	Addresses        []string `json:"addresses"`
	Machines         []Peer   `json:"machines"`
	Unlisted         string   `json:"machines_unlisted,omitempty"`
	GrantsIncomplete bool     `json:"grants_incomplete"`
	Status           Status   `json:"status"`
	Changed          bool     `json:"changed"`
}

// Status says what a preview has checked: nothing. Ownership: no TXT record was looked up and Network was not asked.
// Name: the name is proposed, not registered or answered anywhere. Addresses: read from this machine's own networks,
// never tried from another machine. Approval: no machine or agent is approved for the network (access grants are not that approval). Reachability: no
// connection, tunnel or relay was tried. Each is Unverified.
type Status struct {
	Ownership    string `json:"ownership"`
	Name         string `json:"name"`
	Addresses    string `json:"addresses"`
	Approval     string `json:"approval"`
	Reachability string `json:"reachability"`
}

func unverified() Status {
	return Status{Ownership: Unverified, Name: Unverified, Addresses: Unverified, Approval: Unverified, Reachability: Unverified}
}

// reserved are endings no one can register: names for one machine or one home network, for tests and documentation,
// and the special-use ones. A private network on one of them could never be shown to be the owner's.
var reserved = map[string]bool{
	"alt": true, "arpa": true, "corp": true, "example": true, "home": true, "internal": true, "intranet": true,
	"invalid": true, "lan": true, "local": true, "localhost": true, "onion": true, "private": true, "test": true,
}

// ours are OpenVibe's own domains besides openvibe.<any ending>: a customer's network never lives under them.
var ours = []string{"openre.stream", "open.shoes", "simulator.rest"}

// Domain checks a domain the owner says is theirs and returns it lower case with no trailing dot. It must be a
// registrable kind of name: two labels or more of letters, digits and hyphens; hyphens in a label's third and fourth
// places only for an xn-- label that is the real encoding of a name with other letters; ending in a top-level domain
// the public suffix list (as this build carries it) lists as ICANN's; and the registered domain or a name under it,
// never a public suffix itself (co.uk, github.io). Not an address, not a reserved ending and not one of OpenVibe's own.
// Passing says only that someone could own the name, not that the owner does.
func Domain(s string) (string, error) {
	d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	if d == "" {
		return "", errors.New("name a domain you own, like home.your-name.net (--domain)")
	}
	if _, err := netip.ParseAddr(d); err == nil {
		return "", fmt.Errorf("%s is an address; name a domain you own", d)
	}
	if len(d) > 189 {
		return "", errors.New("that domain is too long: 189 characters at most, so every machine's name on it fits")
	}
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("%s is only an ending; name the whole domain you own, like home.%s", d, d)
	}
	for _, l := range labels {
		if err := checkLabel(l); err != nil {
			return "", fmt.Errorf("%s: %w", d, err)
		}
	}
	last := labels[len(labels)-1]
	if strings.Trim(last, "0123456789") == "" {
		return "", fmt.Errorf("%s is not a domain: it ends in a number", d)
	}
	if reserved[last] {
		return "", fmt.Errorf("no one can own a name ending in .%s; use a domain you registered", last)
	}
	if _, icann := publicsuffix.PublicSuffix("x." + last); !icann {
		return "", fmt.Errorf("%s does not end in a registered top-level domain (.%s is not one); use a domain you registered", d, last)
	}
	if _, err := publicsuffix.EffectiveTLDPlusOne(d); err != nil {
		return "", fmt.Errorf("%s is a public suffix: no one owns it, names are registered under it; name the domain you registered", d)
	}
	second := labels[len(labels)-2]
	if second == "example" && (last == "com" || last == "net" || last == "org") {
		return "", fmt.Errorf("%s.%s is kept for examples; use a domain you registered", second, last)
	}
	if second == "openvibe" {
		return "", fmt.Errorf("%s is OpenVibe's; use a domain you own", d)
	}
	for _, o := range ours {
		if d == o || strings.HasSuffix(d, "."+o) {
			return "", fmt.Errorf("%s is OpenVibe's; use a domain you own", d)
		}
	}
	return d, nil
}

func checkLabel(l string) error {
	if l == "" {
		return errors.New("it has an empty part (two dots together)")
	}
	if len(l) > 63 {
		return fmt.Errorf("%q is longer than 63 characters", l)
	}
	if l[0] == '-' || l[len(l)-1] == '-' {
		return fmt.Errorf("%q starts or ends with a hyphen", l)
	}
	for _, r := range l {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
		case r > 127:
			return fmt.Errorf("%q has letters outside a to z: write the domain in its xn-- form", l)
		default:
			return fmt.Errorf("%q may hold only letters, digits and hyphens", l)
		}
	}
	// Hyphens in the third and fourth places are kept for encoded names (RFC 5891 4.2.3.1). The only such prefix in use
	// is xn--, and then the label must be the exact encoding of a valid name with letters outside a to z.
	if len(l) >= 4 && l[2:4] == "--" {
		if !strings.HasPrefix(l, "xn--") {
			return fmt.Errorf("%q has hyphens in its third and fourth places, which only an xn-- name may have", l)
		}
		u, err := idna.Registration.ToUnicode(l)
		if err != nil || utf8.RuneCountInString(u) == len(u) {
			return fmt.Errorf("%q is not a valid xn-- name", l)
		}
		if back, err := idna.Registration.ToASCII(u); err != nil || back != l {
			return fmt.Errorf("%q is not a valid xn-- name", l)
		}
	}
	return nil
}

// Label turns a machine's name into one DNS label: lower case, the part before the first dot, every run of other
// characters one hyphen, at most 63 characters ("Ada's MacBook.local" is "ada-s-macbook").
func Label(name string) (string, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	if i := strings.IndexByte(n, '.'); i >= 0 {
		n = n[:i]
	}
	var b strings.Builder
	dash := false
	for _, r := range n {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	l := b.String()
	if len(l) > 63 {
		l = l[:63]
	}
	l = strings.TrimRight(l, "-")
	if l == "" {
		return "", errors.New("give this machine a name with letters or digits (--name)")
	}
	return l, nil
}

// Plan is the preview for this machine: its proposed name on the owner's domain and the addresses on its own networks.
// lan is those addresses as specs.LAN reads them; Plan only copies them. Every claim in it is marked unverified.
func Plan(domain, name string, lan []string) (Preview, error) {
	d, err := Domain(domain)
	if err != nil {
		return Preview{}, err
	}
	l, err := Label(name)
	if err != nil {
		return Preview{}, err
	}
	return Preview{Domain: d, Proof: "_openvibe." + d, Host: l + "." + d, Addresses: append([]string{}, lan...), Machines: []Peer{}, Status: unverified()}, nil
}
