package mesh

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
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

// AskCommand builds the request only from an id a shell reads as one plain word, for agent and send, for an hour.
func TestAskCommandOnlyFromAPlainID(t *testing.T) {
	if got := AskCommand("lnk_desk-0001"); got != "openvibe-link access request lnk_desk-0001 --scope agent,send --for 1h" {
		t.Fatalf("got %q", got)
	}
	for _, id := range []string{"", "-x", "--scope", "a b", "a;b", "$(id)", "`id`", "a'b", "a\nb", "lnk_é", "a/b", "a*", strings.Repeat("a", 129)} {
		if got := AskCommand(id); got != "" {
			t.Fatalf("AskCommand(%q) = %q", id, got)
		}
	}
	for _, s := range AskScopes {
		if s != "agent" && s != "send" {
			t.Fatalf("a preview proposes %q", s)
		}
	}
}

// Only a listed machine with no current grant gets Ask; one with a grant either way, one Network did not list, and any
// machine when this machine's own id is unknown get none.
func TestPeersAskOnlyForAListedMachineWithNoGrant(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	d := Directory{
		Self:     "lnk_self0001",
		Machines: []Machine{{ID: "lnk_none0001", Name: "Desktop"}, {ID: "lnk_in000001", Name: "NAS"}, {ID: "lnk_gone0001", Name: "Pi"}},
		Grants: []Grant{
			{ID: "grt_in", From: "lnk_in000001", To: "lnk_self0001", Scopes: []string{"screen"}},
			{ID: "grt_gone", From: "lnk_self0001", To: "lnk_gone0001", Scopes: []string{"send"}, RevokedAt: at("2026-12-21T00:00:00Z")},
			{ID: "grt_unlisted", From: "lnk_self0001", To: "lnk_other001", Scopes: []string{"send"}},
		},
	}
	asks := map[string]string{}
	for _, p := range Peers(d, "home.ada.net", "dell.home.ada.net", now) {
		asks[p.ID] = p.Ask
	}
	if asks["lnk_none0001"] != AskCommand("lnk_none0001") || asks["lnk_gone0001"] != AskCommand("lnk_gone0001") || asks["lnk_none0001"] == "" {
		t.Fatalf("a machine with no current grant has no ask: %v", asks)
	}
	if asks["lnk_in000001"] != "" || asks["lnk_other001"] != "" {
		t.Fatalf("a machine with a grant, or one not listed, has an ask: %v", asks)
	}
	d.Self = ""
	for _, p := range Peers(d, "home.ada.net", "dell.home.ada.net", now) {
		if p.Ask != "" {
			t.Fatalf("an ask without this machine's id: %+v", p)
		}
	}
}

type askTokens struct{}

func (askTokens) Invalidate() {}
func (askTokens) Token(context.Context) (credentials.Secret, error) {
	return credentials.NewSecret("test-node-token"), nil
}

// The command printed under a machine must ask for that machine. `access request` reads an argument without "lnk_"
// as a machine name and looks it up, so an id from Network without that prefix ("backup0001") would ask for the
// machine named "backup0001" instead. Such an id gets no command; a principal is sent as it is.
func TestAskCommandAsksForThatMachineAndNoOther(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	listed := []Machine{{ID: "backup0001", Name: "Laptop"}, {ID: "lnk_01J8Z4M2Q0R7T9YV3K6N8P1W2Y", Name: "backup0001"}, {ID: "lnk_01J8Z4M2Q0R7T9YV3K6N8P1W2Z", Name: "Desktop"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/link/self/send/targets":
			_ = json.NewEncoder(w).Encode(map[string]any{"machines": listed})
		case "/api/v1/link/self/access-requests":
			var body struct {
				Target string `json:"target"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{"target": body.Target})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := &access.Client{Origin: server.URL, Tokens: askTokens{}}
	d := Directory{Self: "lnk_01J8Z4M2Q0R7T9YV3K6N8P1W2X", Machines: listed}
	asked := 0
	for _, p := range Peers(d, "home.ada.net", "dell.home.ada.net", now) {
		if p.Ask == "" {
			continue
		}
		asked++
		words := strings.Fields(p.Ask)
		if len(words) < 4 || words[1] != "access" || words[2] != "request" {
			t.Fatalf("not an access request: %q", p.Ask)
		}
		raw, err := client.Request(context.Background(), words[3], AskScopes, 3600, "", "")
		if err != nil {
			t.Fatalf("%s: %v", p.Ask, err)
		}
		var sent struct{ Target string }
		if json.Unmarshal(raw, &sent) != nil || sent.Target != p.ID {
			t.Fatalf("the command printed under %q (%s) asks for %q", p.Name, p.ID, sent.Target)
		}
	}
	if asked != 2 {
		t.Fatalf("want a command for the two principals, got %d", asked)
	}
	if AskCommand("backup0001") != "" || AskCommand("lnk_") != "" || AskCommand("LNK_desk0001") != "" {
		t.Fatal("an id that is not a principal gets a command")
	}
}

// Network lists only a machine's newest GrantListLimit grants, ended ones too. A full list may have left out an older
// grant that is still current, so a machine with none in it gets no command to ask for one, and the list says so.
func TestPeersAskNothingWhenNetworkCutTheGrantList(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	d := Directory{Self: "lnk_self0001", Machines: []Machine{{ID: "lnk_desk0001", Name: "Desktop"}, {ID: "lnk_nas00001", Name: "NAS"}}}
	// The newest 100: hour-long grants with the NAS, all ended. The Desktop's grant until revoked is older, so Network
	// left it out.
	for i := 0; i < GrantListLimit; i++ {
		d.Grants = append(d.Grants, Grant{ID: "grt_old" + strings.Repeat("x", i%7), From: "lnk_self0001", To: "lnk_nas00001", Scopes: []string{"send"}, ExpiresAt: at("2026-12-01T00:00:00Z")})
	}
	if !GrantsCut(d) {
		t.Fatal("a full list is not marked as possibly cut")
	}
	for _, p := range Peers(d, "home.ada.net", "dell.home.ada.net", now) {
		if p.Ask != "" {
			t.Fatalf("an ask from a list Network may have cut: %+v", p)
		}
	}
	d.Grants = d.Grants[:GrantListLimit-1]
	if GrantsCut(d) {
		t.Fatal("a shorter list is marked as cut")
	}
	asked := 0
	for _, p := range Peers(d, "home.ada.net", "dell.home.ada.net", now) {
		if p.Ask != "" {
			asked++
		}
	}
	if asked != 2 {
		t.Fatalf("want both machines asked for from a whole list, got %d", asked)
	}
}
