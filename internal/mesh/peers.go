package mesh

import (
	"sort"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
)

// Directory is what Network says about the owner's machines, as the running Link passes it to a preview: this
// machine's principal, the owner's other paired machines (id, name, online; never a key or an address) and the access
// grants this machine holds or gave (no token). A preview only reads it. GrantsIncomplete says Network's grant list
// reached its cap (GrantListCap): older grants, current ones among them, may be missing from it.
type Directory struct {
	Self             string    `json:"self"`
	Machines         []Machine `json:"machines"`
	Grants           []Grant   `json:"grants"`
	GrantsIncomplete bool      `json:"grants_incomplete"`
}

// GrantListCap is how many grants Network lists for a machine at most: the newest, revoked and expired ones included
// (OpenVibe.Network server/link/access.js, GET /api/v1/link/self/access-grants, LIMIT 100), with no next page. A list
// that long may leave out an older grant that is still current, so a preview never reads its end as "no grant".
const GrantListCap = 100

// Capped says whether the grant list may be missing grants: the running Link marked it so, or it holds as many as
// Network lists at most.
func (d Directory) Capped() bool {
	return d.GrantsIncomplete || len(d.Grants) >= GrantListCap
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
// GrantsIncomplete marks Grants as possibly missing a current grant, because Network's list was capped (an empty
// Grants then does not mean nothing connects it). Reachability is always unverified: nothing is tried.
type Peer struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Host             string      `json:"host"`
	NameClash        bool        `json:"name_clash,omitempty"`
	NotListed        bool        `json:"not_listed,omitempty"`
	Online           bool        `json:"online"`
	Grants           []PeerGrant `json:"grants"`
	GrantsIncomplete bool        `json:"grants_incomplete"`
	Reachability     string      `json:"reachability"`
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

// Peers lists the owner's other machines under domain (already checked by Domain) with the current grants between
// each and this machine (host is this machine's proposed name, for clashes). A current grant with a machine Network did
// not list is never dropped: that machine is added, marked NotListed, since the grant still connects it. Without Self
// no grant can be placed, so none is shown. When Network's grant list was capped, every peer is marked GrantsIncomplete.
// Machines come sorted by name.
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
	capped := d.Capped()
	for i := range peers {
		peers[i].NameClash = peers[i].Host != "" && seen[peers[i].Host] > 1
		peers[i].GrantsIncomplete = capped
	}
	sort.SliceStable(peers, func(i, j int) bool {
		if peers[i].Name != peers[j].Name {
			return peers[i].Name < peers[j].Name
		}
		return peers[i].ID < peers[j].ID
	})
	return peers
}
