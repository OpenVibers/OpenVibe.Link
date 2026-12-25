package mesh

import (
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
)

// Directory is what Network says about the owner's machines, as the running Link passes it to a preview: this
// machine's principal, the owner's other paired machines (id, name, online; never a key or an address) and the access
// grants this machine holds or gave (no token). A preview only reads it.
type Directory struct {
	Self     string    `json:"self"`
	Machines []Machine `json:"machines"`
	Grants   []Grant   `json:"grants"`
}

// Machine is one of the owner's paired machines. Online is Network's last report, not a check from here.
type Machine struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

// Grant is one access grant as Network lists it: From may use To for Scopes until ExpiresAt (nil: until revoked).
type Grant struct {
	ID        string   `json:"id"`
	From      string   `json:"from_principal"`
	To        string   `json:"to_principal"`
	Scopes    []string `json:"scopes"`
	ExpiresAt *string  `json:"expires_at"`
	RevokedAt *string  `json:"revoked_at"`
}

// Peer is another of the owner's machines as a private network would show it: its proposed name on the domain and
// the current grants between it and this machine. Direction "out" means this machine may use the peer, "in" the
// reverse. A peer with no grant would not be connected. NameClash marks a proposed name another machine would also get.
// NotListed marks a machine Network did not list among the owner's (it has no Link Send key, or it is another person's)
// that a current grant still connects to this one: it has only its id, no name, host or online state.
// Reachability is always unverified: nothing is tried.
type Peer struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Host         string      `json:"host"`
	NameClash    bool        `json:"name_clash,omitempty"`
	NotListed    bool        `json:"not_listed,omitempty"`
	Online       bool        `json:"online"`
	Grants       []PeerGrant `json:"grants"`
	Ask          string      `json:"ask,omitempty"`
	Reachability string      `json:"reachability"`
}

// AskScopes are the scopes a preview proposes asking for: message the machine's agents and send it files. They are the
// two a same-owner grant may hold until revoked, and the least a private network for agents and personal use needs. A
// preview never proposes screen, desk, computer or worker.
var AskScopes = []string{"agent", "send"}

// safeID is a machine principal a shell reads as one plain word: it starts with "lnk_" (never "-", so never a flag) and
// has nothing a shell would expand, split or quote. `access request` looks an argument without "lnk_" up as a machine
// name, so an id without it would ask for whichever machine has that name, not this one.
var safeID = regexp.MustCompile(`^lnk_[A-Za-z0-9_-]{1,124}$`)

// AskCommand is the command that would ask a machine's owner for a grant to it: for AskScopes, for the request's
// default hour. A preview prints it and never runs it. It is "" for an id that is not a principal a shell reads as one
// plain word, so a machine id from Network can never put other text into a command a person pastes or make the
// command ask for another machine.
func AskCommand(id string) string {
	if !safeID.MatchString(id) {
		return ""
	}
	return "openvibe-link access request " + id + " --scope " + strings.Join(AskScopes, ",") + " --for 1h"
}

// PeerGrant is one current grant between this machine and a peer.
type PeerGrant struct {
	ID        string   `json:"id"`
	Direction string   `json:"direction"`
	Scopes    []string `json:"scopes"`
	ExpiresAt *string  `json:"expires_at"`
}

// Current says whether a grant is in force at now: not revoked, and no expiry or one in the future. An expiry that
// cannot be read counts as ended, so a preview never shows more access than there is.
func (g Grant) Current(now time.Time) bool {
	if g.RevokedAt != nil {
		return false
	}
	if g.ExpiresAt == nil {
		return true
	}
	at, err := time.Parse(time.RFC3339, *g.ExpiresAt)
	return err == nil && at.After(now)
}

// Usable says whether the grant names at least one scope and only scopes this Link knows, and has an id: the grant
// verifier refuses a token with an unknown scope or none, and a grant without an id has no token to fetch. A grant
// that is not usable connects nothing, so a preview never shows it.
func (g Grant) Usable() bool {
	if g.ID == "" || len(g.Scopes) == 0 {
		return false
	}
	for _, s := range g.Scopes {
		if !access.ValidScope(s) {
			return false
		}
	}
	return true
}

// GrantListLimit is the most grants Network lists for a machine: its newest, ended and revoked ones included
// (OpenVibe.Network server/link/access.js, GET /api/v1/link/self/access-grants). A list that long may have left out an
// older grant that is still current.
const GrantListLimit = 100

// GrantsCut says whether Network's grant list may be missing some: then "no current grant" is not known for a machine.
func GrantsCut(d Directory) bool { return len(d.Grants) >= GrantListLimit }

// Peers lists the owner's other machines under domain (already checked by Domain) with the current grants between
// each and this machine (host is this machine's proposed name, for clashes). A current grant with a machine Network did
// not list is never dropped: that machine is added, marked NotListed, since the grant still connects it. Without Self
// no grant can be placed, so none is shown and no request is proposed. A listed machine with no current grant gets Ask,
// the request a person could run for one, unless Network's list may have been cut (GrantsCut). Machines come sorted by
// name.
func Peers(d Directory, domain, host string, now time.Time) []Peer {
	peers := []Peer{}
	seen := map[string]int{host: 1}
	index := map[string]int{}
	for _, m := range d.Machines {
		if m.ID == "" || m.ID == d.Self {
			continue
		}
		if _, dup := index[m.ID]; dup {
			continue
		}
		p := Peer{ID: m.ID, Name: m.Name, Online: m.Online, Grants: []PeerGrant{}, Reachability: Unverified}
		if l, err := Label(m.Name); err == nil {
			p.Host = l + "." + domain
			seen[p.Host]++
		}
		index[m.ID] = len(peers)
		peers = append(peers, p)
	}
	for _, g := range d.Grants {
		if d.Self == "" || !g.Current(now) || !g.Usable() {
			continue
		}
		dir, other := "", ""
		switch {
		case g.From == d.Self && g.To != d.Self:
			dir, other = "out", g.To
		case g.To == d.Self && g.From != d.Self:
			dir, other = "in", g.From
		default:
			continue
		}
		if other == "" {
			continue
		}
		i, ok := index[other]
		if !ok {
			i = len(peers)
			index[other] = i
			peers = append(peers, Peer{ID: other, NotListed: true, Grants: []PeerGrant{}, Reachability: Unverified})
		}
		peers[i].Grants = append(peers[i].Grants, PeerGrant{ID: g.ID, Direction: dir, Scopes: append([]string{}, g.Scopes...), ExpiresAt: g.ExpiresAt})
	}
	for i := range peers {
		peers[i].NameClash = peers[i].Host != "" && seen[peers[i].Host] > 1
		// Only a listed machine with no current grant gets the command. Without Self no grant could be placed, and from
		// a list Network may have cut an older current grant may be missing, so then "none" is not known and nothing
		// is proposed.
		if d.Self != "" && !GrantsCut(d) && !peers[i].NotListed && len(peers[i].Grants) == 0 {
			peers[i].Ask = AskCommand(peers[i].ID)
		}
	}
	sort.SliceStable(peers, func(i, j int) bool {
		if peers[i].Name != peers[j].Name {
			return peers[i].Name < peers[j].Name
		}
		return peers[i].ID < peers[j].ID
	})
	return peers
}
