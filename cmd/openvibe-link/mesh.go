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
// else: it sends nothing, publishes no name and makes no tunnel, route or record.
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
	fmt.Fprintln(stdout, "Preview only: nothing was set up, and nothing left this machine.")
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "  Domain        "+p.Domain)
	fmt.Fprintln(stdout, "  This machine  "+p.Host)
	fmt.Fprintln(stdout, "  Addresses     "+addrs)
	fmt.Fprintln(stdout, "  Reached by    only machines and agents you approve, each with its own grant")
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "OpenVibe does not run private networks yet. To start one, you would add a TXT record at")
	fmt.Fprintln(stdout, p.Proof+" to show the domain is yours, then approve each machine yourself.")
	return nil
}

// meshLAN reads this machine's own network addresses; a test sets its own.
var meshLAN = specs.LAN
