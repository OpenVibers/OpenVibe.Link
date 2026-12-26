package mesh

import (
	"testing"
	"time"
)

func at(s string) *string { return &s }

// Peers lists the owner's other machines with only the current grants between each and this machine, in the right
// direction, and flags a name two machines would share.
func TestPeersShowsCurrentGrantsBetweenThisMachineAndEachOther(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	d := Directory{
		Self: "lnk_self0001",
		Machines: []Machine{
			{ID: "lnk_self0001", Name: "Dell Laptop"},
			{ID: "lnk_nas00001", Name: "NAS", Online: true},
			{ID: "lnk_desk0001", Name: "Desktop"},
			{ID: "lnk_lap00002", Name: "dell-laptop"},
			{ID: "lnk_dots0001", Name: "..."},
		},
		Grants: []Grant{
			{ID: "grt_out", From: "lnk_self0001", To: "lnk_nas00001", Scopes: []string{"send"}},
			{ID: "grt_in", From: "lnk_nas00001", To: "lnk_self0001", Scopes: []string{"screen"}, ExpiresAt: at("2026-12-22T13:00:00Z")},
			{ID: "grt_revoked", From: "lnk_self0001", To: "lnk_desk0001", Scopes: []string{"agent"}, RevokedAt: at("2026-12-21T00:00:00Z")},
			{ID: "grt_expired", From: "lnk_desk0001", To: "lnk_self0001", Scopes: []string{"agent"}, ExpiresAt: at("2026-12-22T11:00:00Z")},
			{ID: "grt_unreadable", From: "lnk_self0001", To: "lnk_desk0001", Scopes: []string{"desk"}, ExpiresAt: at("soon")},
			{ID: "grt_others", From: "lnk_desk0001", To: "lnk_nas00001", Scopes: []string{"send"}},
		},
	}
	peers := Peers(d, "home.ada.net", "dell-laptop.home.ada.net", now)
	if len(peers) != 4 {
		t.Fatalf("want the four other machines, got %+v", peers)
	}
	byID := map[string]Peer{}
	for _, p := range peers {
		byID[p.ID] = p
		if p.Reachability != Unverified {
			t.Fatalf("%s reachability %q", p.ID, p.Reachability)
		}
	}
	if _, self := byID["lnk_self0001"]; self {
		t.Fatal("this machine is listed as another")
	}
	nas := byID["lnk_nas00001"]
	if nas.Host != "nas.home.ada.net" || !nas.Online || len(nas.Grants) != 2 ||
		nas.Grants[0].ID != "grt_out" || nas.Grants[0].Direction != "out" || nas.Grants[0].ExpiresAt != nil ||
		nas.Grants[1].ID != "grt_in" || nas.Grants[1].Direction != "in" {
		t.Fatalf("nas: %+v", nas)
	}
	if g := byID["lnk_desk0001"].Grants; len(g) != 0 {
		t.Fatalf("revoked, expired, unreadable or other machines' grants shown: %+v", g)
	}
	if lap := byID["lnk_lap00002"]; !lap.NameClash || byID["lnk_nas00001"].NameClash {
		t.Fatalf("name clash: %+v", peers)
	}
	if dots := byID["lnk_dots0001"]; dots.Host != "" || dots.NameClash {
		t.Fatalf("a name with no letters: %+v", dots)
	}
	if peers[0].Name != "..." || peers[3].Name != "dell-laptop" {
		t.Fatalf("not sorted by name: %+v", peers)
	}

	// Without this machine's own id no grant can be placed, so none is shown.
	d.Self = ""
	for _, p := range Peers(d, "home.ada.net", "x.home.ada.net", now) {
		if len(p.Grants) != 0 {
			t.Fatalf("grants shown without knowing this machine: %+v", p)
		}
	}
}

// Network lists only the machines that have a Link Send key (an older release, a robot or a failed key registration
// leaves one out), and a grant can name another person's machine. A current grant between this machine and one that is
// not on the list still connects them: it is shown under that machine's id, marked as not listed, never dropped. A
// revoked or expired one, or one between two other machines, still is.
func TestPeersKeepsCurrentGrantsWithAMachineNotListed(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	d := Directory{
		Self:     "lnk_self0001",
		Machines: []Machine{{ID: "lnk_nas00001", Name: "NAS", Online: true}},
		Grants: []Grant{
			{ID: "grt_pi_in", From: "lnk_pi000001", To: "lnk_self0001", Scopes: []string{"computer"}},
			{ID: "grt_pi_out", From: "lnk_self0001", To: "lnk_pi000001", Scopes: []string{"send"}, ExpiresAt: at("2026-12-22T13:00:00Z")},
			{ID: "grt_old_gone", From: "lnk_old00001", To: "lnk_self0001", Scopes: []string{"screen"}, RevokedAt: at("2026-12-21T00:00:00Z")},
			{ID: "grt_old_over", From: "lnk_self0001", To: "lnk_old00001", Scopes: []string{"screen"}, ExpiresAt: at("2026-12-22T11:00:00Z")},
			{ID: "grt_others", From: "lnk_pi000001", To: "lnk_nas00001", Scopes: []string{"send"}},
			{ID: "grt_self", From: "lnk_self0001", To: "lnk_self0001", Scopes: []string{"send"}},
		},
	}
	peers := Peers(d, "home.ada.net", "dell-laptop.home.ada.net", now)
	if len(peers) != 2 {
		t.Fatalf("want NAS and the machine not listed, got %+v", peers)
	}
	pi, nas := peers[0], peers[1]
	if nas.ID != "lnk_nas00001" || nas.NotListed || len(nas.Grants) != 0 {
		t.Fatalf("nas: %+v", nas)
	}
	if pi.ID != "lnk_pi000001" || !pi.NotListed || pi.Name != "" || pi.Host != "" || pi.Online || pi.NameClash || pi.Reachability != Unverified ||
		len(pi.Grants) != 2 || pi.Grants[0].ID != "grt_pi_in" || pi.Grants[0].Direction != "in" || pi.Grants[0].Scopes[0] != "computer" ||
		pi.Grants[1].ID != "grt_pi_out" || pi.Grants[1].Direction != "out" {
		t.Fatalf("the machine not listed: %+v", pi)
	}
}

// A grant only connects two machines through the scopes it carries, and the grant verifier refuses a token with no
// scope or with one it does not know. Such a grant, or one with no id (nothing can fetch its token), connects nothing:
// it is never shown as a current grant, and never adds a machine Network did not list.
func TestPeersLeavesOutGrantsTheVerifierWouldRefuse(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	d := Directory{
		Self:     "lnk_self0001",
		Machines: []Machine{{ID: "lnk_nas00001", Name: "NAS", Online: true}},
		Grants: []Grant{
			{ID: "grt_none", From: "lnk_self0001", To: "lnk_nas00001", Scopes: []string{}},
			{ID: "grt_nil", From: "lnk_nas00001", To: "lnk_self0001"},
			{ID: "grt_admin", From: "lnk_nas00001", To: "lnk_self0001", Scopes: []string{"admin"}},
			{ID: "grt_mixed", From: "lnk_self0001", To: "lnk_nas00001", Scopes: []string{"screen", "admin"}},
			{ID: "", From: "lnk_self0001", To: "lnk_nas00001", Scopes: []string{"send"}},
			{ID: "grt_pi_admin", From: "lnk_pi000001", To: "lnk_self0001", Scopes: []string{"root"}},
			{ID: "grt_ok", From: "lnk_nas00001", To: "lnk_self0001", Scopes: []string{"agent", "send"}},
		},
	}
	peers := Peers(d, "home.ada.net", "dell-laptop.home.ada.net", now)
	if len(peers) != 1 {
		t.Fatalf("a grant the verifier would refuse added a machine: %+v", peers)
	}
	if g := peers[0].Grants; len(g) != 1 || g[0].ID != "grt_ok" || len(g[0].Scopes) != 2 {
		t.Fatalf("want only grt_ok, got %+v", g)
	}
}

// Network lists only the newest GrantListCap grants with this machine, revoked ones too. One permanent grant followed
// by 100 revoked ones leaves Network's list with only the revoked: the peer then shows no grant, and the preview must
// say its list may be missing one instead of reading the empty list as "none".
func TestPeersMarksACappedGrantListIncomplete(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	revoked := make([]Grant, 0, GrantListCap)
	for i := 0; i < GrantListCap; i++ {
		revoked = append(revoked, Grant{ID: "grt_old", From: "lnk_self0001", To: "lnk_nas00001", Scopes: []string{"send"}, RevokedAt: at("2026-12-21T00:00:00Z")})
	}
	d := Directory{Self: "lnk_self0001", Machines: []Machine{{ID: "lnk_nas00001", Name: "NAS"}}, Grants: revoked}
	if !d.Capped() {
		t.Fatal("a list at Network's cap is not marked incomplete")
	}
	peers := Peers(d, "home.ada.net", "dell-laptop.home.ada.net", now)
	if len(peers) != 1 || len(peers[0].Grants) != 0 || !peers[0].GrantsIncomplete {
		t.Fatalf("a capped list read as complete: %+v", peers)
	}
	// The running Link's own mark counts even when the list it passed on is shorter.
	if !(Directory{GrantsIncomplete: true}).Capped() {
		t.Fatal("the Link's mark is ignored")
	}
	// Below the cap the list is all Network has, and an empty grant list means none.
	d.Grants = revoked[:GrantListCap-1]
	if d.Capped() {
		t.Fatal("a list below the cap is marked incomplete")
	}
	if peers := Peers(d, "home.ada.net", "dell-laptop.home.ada.net", now); len(peers) != 1 || peers[0].GrantsIncomplete {
		t.Fatalf("below the cap: %+v", peers)
	}
}
