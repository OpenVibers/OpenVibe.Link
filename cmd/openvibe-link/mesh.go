package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/OpenVibers/OpenVibe.Link/internal/mesh"
	"github.com/OpenVibers/OpenVibe.Link/internal/specs"
)

// cmdMeshPreview prints what a private network on a domain the owner holds would give this machine (plan item 167, an
// exploration; docs/private-network.md). It reads the hostname and this machine's own network addresses and nothing
// else: it sends nothing, publishes no name and makes no tunnel, route or record. It checks none of what it shows, so
// the domain's ownership, the name, the addresses, approval and reachability are all printed as unverified.
func cmdMeshPreview(domain, name string, lan []string, asJSON bool, stdout io.Writer) error {
	if strings.TrimSpace(name) == "" {
		h, err := os.Hostname()
		if err != nil {
			return fmt.Errorf("could not read this machine's name; pass --name: %w", err)
		}
		name = h
	}
	p, err := mesh.Plan(domain, name, lan)
	if err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(p)
	}
	addrs := "none found on this machine's own networks"
	if len(p.Addresses) > 0 {
		addrs = strings.Join(p.Addresses, ", ")
	}
	fmt.Fprintln(stdout, "Preview only: nothing was set up, nothing was checked, and nothing left this machine.")
	fmt.Fprintln(stdout, "Every line below is unverified.")
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "  Domain        "+p.Domain)
	fmt.Fprintln(stdout, "  Ownership     "+p.Status.Ownership+": no TXT record was looked up and OpenVibe was not asked")
	fmt.Fprintln(stdout, "  This machine  "+p.Host+" ("+p.Status.Name+": proposed, not registered or answered anywhere)")
	fmt.Fprintln(stdout, "  Addresses     "+addrs+" ("+p.Status.Addresses+": read from this machine's own networks, not tried from another machine)")
	fmt.Fprintln(stdout, "  Approval      "+p.Status.Approval+": no machine or agent is approved and no grant exists")
	fmt.Fprintln(stdout, "  Reachability  "+p.Status.Reachability+": no connection, tunnel or relay was tried")
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "OpenVibe does not run private networks yet. If it did, you would add a TXT record at")
	fmt.Fprintln(stdout, p.Proof+" to show the domain is yours, then approve each machine yourself.")
	return nil
}

// meshLAN reads this machine's own network addresses; a test sets its own.
var meshLAN = specs.LAN
