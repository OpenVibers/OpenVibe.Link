package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/mesh"
	"github.com/OpenVibers/OpenVibe.Link/internal/specs"
)

// cmdMeshPreview prints what a private network on a domain the owner holds would give this machine (plan item 167, an
// exploration; docs/private-network.md). It reads the hostname, this machine's own network addresses and, from the
// running Link (list), the owner's other paired machines and the access grants between them and this one. It changes
// nothing: it publishes no name, makes no tunnel, route, record or grant. It checks none of what it shows, so the
// domain's ownership, the names, the addresses, approval and reachability are all printed as unverified.
func cmdMeshPreview(domain, name string, lan []string, list func() (mesh.Directory, error), asJSON bool, stdout io.Writer) error {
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
	if dir, err := list(); err != nil {
		p.Unlisted = err.Error()
	} else {
		p.Machines = mesh.Peers(dir, p.Domain, p.Host, time.Now())
		p.GrantsIncomplete = dir.Capped()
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
	fmt.Fprintln(stdout, "Preview only: nothing was set up and nothing was checked. At most, the running Link asked")
	fmt.Fprintln(stdout, "OpenVibe.Network for your machines and grants; nothing was changed there.")
	fmt.Fprintln(stdout, "Every line below is unverified.")
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "  Domain        "+p.Domain)
	fmt.Fprintln(stdout, "  Ownership     "+p.Status.Ownership+": no TXT record was looked up and OpenVibe was not asked")
	fmt.Fprintln(stdout, "  This machine  "+p.Host+" ("+p.Status.Name+": proposed, not registered or answered anywhere)")
	fmt.Fprintln(stdout, "  Addresses     "+addrs+" ("+p.Status.Addresses+": read from this machine's own networks, not tried from another machine)")
	fmt.Fprintln(stdout, "  Approval      "+p.Status.Approval+": no machine or agent is approved for this network; access grants are not that")
	fmt.Fprintln(stdout, "  Reachability  "+p.Status.Reachability+": no connection, tunnel or relay was tried")
	fmt.Fprintln(stdout)
	printMeshMachines(stdout, p)
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "OpenVibe does not run private networks yet. If it did, you would add a TXT record at")
	fmt.Fprintln(stdout, p.Proof+" to show the domain is yours, then approve each machine yourself.")
	return nil
}

// printMeshMachines lists the owner's other machines with the grants that would connect each to this one today.
func printMeshMachines(stdout io.Writer, p mesh.Preview) {
	if p.Unlisted != "" {
		fmt.Fprintln(stdout, "Your other machines: not listed ("+p.Unlisted+").")
		return
	}
	// Network lists only its newest grants, revoked ones too: past that cap an older grant may still be current, so
	// the preview never says that none is.
	capped := fmt.Sprintf("Network listed only its %d newest grants with this machine, so an older current grant may be missing", mesh.GrantListCap)
	if len(p.Machines) == 0 {
		if p.GrantsIncomplete {
			fmt.Fprintln(stdout, "Your other machines: none listed besides this one, and no current grant among those listed ("+capped+").")
			return
		}
		fmt.Fprintln(stdout, "Your other machines: none listed besides this one, and no current grant connects this machine to another.")
		return
	}
	fmt.Fprintln(stdout, "Your other machines (unverified: nothing was tried; a grant is what would connect them):")
	if p.GrantsIncomplete {
		fmt.Fprintln(stdout, "  The grants below may be incomplete: "+capped+".")
	}
	for _, m := range p.Machines {
		peer := m.Name
		if m.NotListed {
			// A current grant names it, but Network did not list it among your machines: only its id is known.
			peer = "that machine"
			fmt.Fprintln(stdout, "  "+m.ID+"  not on Network's list of your machines (no Link Send key, or another person's), but a current grant connects it")
		} else {
			host := m.Host
			if host == "" {
				host = "(no name with letters or digits)"
			}
			state := "offline"
			if m.Online {
				state = "online"
			}
			line := "  " + host + "  " + m.Name + ", " + state + " when Network last saw it"
			if m.NameClash {
				line += "; another machine would get the same name"
			}
			fmt.Fprintln(stdout, line)
		}
		if len(m.Grants) == 0 {
			if m.GrantsIncomplete {
				fmt.Fprintln(stdout, "    no current grant among those Network listed; an older one may still connect it")
			} else {
				fmt.Fprintln(stdout, "    no current grant: it would not connect to this machine")
			}
		} else if m.GrantsIncomplete {
			fmt.Fprintln(stdout, "    (more current grants may exist: Network's list was cut off)")
		}
		for _, g := range m.Grants {
			who := "this machine may: "
			if g.Direction == "in" {
				who = peer + " may: "
			}
			until := "until you take it back"
			if g.ExpiresAt != nil {
				until = accessLeft(*g.ExpiresAt)
			}
			fmt.Fprintln(stdout, "    "+who+meshScopes(g.Scopes)+" · "+until+" · "+g.ID)
		}
	}
}

// meshScopes names what a grant lets its holder do on the other machine.
func meshScopes(scopes []string) string {
	words := map[string]string{"agent": "message its agents", "send": "send it files", "screen": "watch its screen",
		"desk": "use a private desk on it", "computer": "control it", "worker": "run jobs in its sandbox"}
	var parts []string
	for _, s := range scopes {
		if w := words[s]; w != "" {
			parts = append(parts, w)
		}
	}
	if len(parts) == 0 {
		return "nothing it names"
	}
	return strings.Join(parts, ", ")
}

// meshLister asks the running Link for the owner's machines and grants (a read on Network, nothing written).
func meshLister(g *globals) func() (mesh.Directory, error) {
	return func() (mesh.Directory, error) { return meshDirectory(g) }
}

func meshDirectory(g *globals) (mesh.Directory, error) {
	var dir mesh.Directory
	resp, err := localctl.Call(g.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdAccess, ID: "machines"}, localctl.AccessCallTimeout)
	var dial *net.OpError
	switch {
	case resp.Error == "unknown access action":
		return dir, errors.New("the running Link is older than this command; restart it")
	case resp.Error != "":
		return dir, err // the Link's own words: not paired through Network, or Network refused
	case err != nil && errors.As(err, &dial) && dial.Op == "dial":
		return dir, errors.New("start OpenVibe Link on this machine, paired through OpenVibe.Network, to see them")
	case err != nil:
		// The Link took the request but gave no answer: it is running, and OpenVibe.Network was slow or unreachable.
		return dir, errors.New("the running Link did not answer in time; OpenVibe.Network may be slow, try again")
	}
	if json.Unmarshal(resp.Data, &dir) != nil {
		return dir, errors.New("the running Link returned an invalid machine list")
	}
	return dir, nil
}

// meshLAN reads this machine's own network addresses; a test sets its own.
var meshLAN = specs.LAN
