package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/mesh"
)

type meshTokens struct{}

func (meshTokens) Invalidate() {}
func (meshTokens) Token(context.Context) (credentials.Secret, error) {
	return credentials.NewSecret("node-token"), nil
}

// The `machines` access action gives `mesh preview` the owner's machines and grants with this machine's id, and
// nothing else Network sent: no receive key, address or token.
func TestAccessMachinesForMeshPreview(t *testing.T) {
	var writes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes++
		}
		switch r.URL.Path {
		case "/api/v1/link/self/send/targets":
			_, _ = w.Write([]byte(`{"machines":[{"id":"lnk_nas00001","name":"NAS","online":true,"public_key":{"kty":"OKP","x":"secret-key"},"lan":["192.168.1.9"]}]}`))
		case "/api/v1/link/self/access-grants":
			_, _ = w.Write([]byte(`{"grants":[{"id":"grt_1","from_principal":"lnk_self0001","to_principal":"lnk_nas00001","scopes":["send"],"expires_at":null,"token":"grant-token"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	n := &Agent{accessClient: &access.Client{Origin: server.URL, Tokens: meshTokens{}}, opt: Options{Creds: &credentials.Credentials{Principal: "lnk_self0001"}}}
	resp := n.accessControl("machines", nil)
	if !resp.OK {
		t.Fatalf("machines: %+v", resp)
	}
	for _, leak := range []string{"secret-key", "192.168.1.9", "grant-token", "public_key", `"lan"`} {
		if strings.Contains(string(resp.Data), leak) {
			t.Fatalf("passed on %q: %s", leak, resp.Data)
		}
	}
	var dir mesh.Directory
	if json.Unmarshal(resp.Data, &dir) != nil || dir.Self != "lnk_self0001" || len(dir.Machines) != 1 || dir.Machines[0].Name != "NAS" ||
		!dir.Machines[0].Online || len(dir.Grants) != 1 || dir.Grants[0].To != "lnk_nas00001" {
		t.Fatalf("directory: %s", resp.Data)
	}
	if writes != 0 {
		t.Fatalf("the preview's read wrote to Network %d times", writes)
	}
}

// A 2xx answer without the list (an empty body, `{}`, `null`, a list under another key) is not "no machines" or "no
// grants": the preview would then say that nothing connects this machine when Network simply did not say. It is refused.
func TestAccessMachinesRefusesAnAnswerWithoutTheList(t *testing.T) {
	good := map[string]string{
		"/api/v1/link/self/send/targets":  `{"machines":[{"id":"lnk_nas00001","name":"NAS","online":true}]}`,
		"/api/v1/link/self/access-grants": `{"grants":[{"id":"grt_1","from_principal":"lnk_nas00001","to_principal":"lnk_self0001","scopes":["computer"],"expires_at":null}]}`,
	}
	for _, path := range []string{"/api/v1/link/self/send/targets", "/api/v1/link/self/access-grants"} {
		for _, body := range []string{"", "{}", "null", `{"items":[]}`, `{"machines":null,"grants":null}`} {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer, ok := good[r.URL.Path]
				if !ok {
					http.NotFound(w, r)
					return
				}
				if r.URL.Path == path {
					answer = body
				}
				_, _ = w.Write([]byte(answer))
			}))
			n := &Agent{accessClient: &access.Client{Origin: server.URL, Tokens: meshTokens{}}, opt: Options{Creds: &credentials.Credentials{Principal: "lnk_self0001"}}}
			resp := n.accessControl("machines", nil)
			server.Close()
			if resp.OK || !strings.Contains(resp.Error, "invalid machine list") {
				t.Fatalf("%s answered %q: %+v %s", path, body, resp, resp.Data)
			}
		}
	}
}

// Link's window reads "Your private network" through the same read as `mesh preview`: the same directory, and the
// same refusal when this machine's own id is not known (without it every grant would be dropped and the list would say
// that nothing connects this machine).
func TestPanelNetworkIsTheSameReadAsMeshPreview(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/link/self/send/targets":
			_, _ = w.Write([]byte(`{"machines":[{"id":"lnk_nas00001","name":"NAS","online":true,"public_key":{"x":"secret-key"}}]}`))
		case "/api/v1/link/self/access-grants":
			_, _ = w.Write([]byte(`{"grants":[{"id":"grt_1","from_principal":"lnk_nas00001","to_principal":"lnk_self0001","scopes":["computer"],"expires_at":null,"token":"grant-token"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	n := &Agent{accessClient: &access.Client{Origin: server.URL, Tokens: meshTokens{}}, opt: Options{Creds: &credentials.Credentials{Principal: "lnk_self0001"}}}
	dir, err := n.panelNetwork()
	if err != nil {
		t.Fatal(err)
	}
	resp := n.accessControl("machines", nil)
	var cli mesh.Directory
	if !resp.OK || json.Unmarshal(resp.Data, &cli) != nil || !reflect.DeepEqual(dir, cli) || dir.Self != "lnk_self0001" || len(dir.Grants) != 1 {
		t.Fatalf("window %+v, preview %+v %s", dir, resp, resp.Data)
	}
	for _, creds := range []*credentials.Credentials{nil, {}} {
		n.opt.Creds = creds
		if _, err := n.panelNetwork(); err == nil || !strings.Contains(err.Error(), "own id") {
			t.Fatalf("window without this machine's id: %v", err)
		}
		if resp := n.accessControl("machines", nil); resp.OK || !strings.Contains(resp.Error, "own id") {
			t.Fatalf("preview without this machine's id: %+v", resp)
		}
	}
	n.accessClient = nil
	if _, err := n.panelNetwork(); err == nil || !strings.Contains(err.Error(), "pair this machine") {
		t.Fatalf("not paired through Network: %v", err)
	}
}

// Network lists only the newest mesh.GrantListCap grants with this machine, revoked ones too, and has no next page.
// One permanent grant followed by 100 revoked ones leaves only the revoked in its list, so the socket reply (read by
// `mesh preview` and by any direct `access machines` caller) and Link's window both say the list may be incomplete; a
// shorter one does not. The window gets the same directory: it must not read the cut-off list as "Not connected".
func TestAccessMachinesMarksACappedGrantList(t *testing.T) {
	for _, count := range []int{mesh.GrantListCap + 1, mesh.GrantListCap, mesh.GrantListCap - 1} {
		var grants []string
		for i := 0; i < count; i++ {
			grants = append(grants, `{"id":"grt_`+strconv.Itoa(i)+`","from_principal":"lnk_self0001","to_principal":"lnk_nas00001","scopes":["send"],"expires_at":null,"revoked_at":"2026-12-01T00:00:00Z"}`)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/link/self/send/targets":
				_, _ = w.Write([]byte(`{"machines":[{"id":"lnk_nas00001","name":"NAS","online":true}]}`))
			case "/api/v1/link/self/access-grants":
				_, _ = w.Write([]byte(`{"grants":[` + strings.Join(grants, ",") + `]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		n := &Agent{accessClient: &access.Client{Origin: server.URL, Tokens: meshTokens{}}, opt: Options{Creds: &credentials.Credentials{Principal: "lnk_self0001"}}}
		resp := n.accessControl("machines", nil)
		window, err := n.panelNetwork()
		server.Close()
		var reply struct {
			Grants     []mesh.Grant `json:"grants"`
			Incomplete *bool        `json:"grants_incomplete"`
		}
		if !resp.OK || json.Unmarshal(resp.Data, &reply) != nil || len(reply.Grants) != count || reply.Incomplete == nil ||
			*reply.Incomplete != (count >= mesh.GrantListCap) {
			t.Fatalf("%d grants: %+v %s", count, resp, resp.Data)
		}
		if err != nil || len(window.Grants) != count || window.GrantsIncomplete != (count >= mesh.GrantListCap) {
			t.Fatalf("window with %d grants listed: %v, incomplete %v", count, err, window.GrantsIncomplete)
		}
	}
}
