package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/send"
)

func blindFillTestNode(t *testing.T) (*Agent, string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "lockeropen", "testdata", "sdk-link-send-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Private   send.JWK `json:"private_jwk"`
		Envelope  string   `json:"envelope_base64"`
		Recipient struct {
			ID string `json:"id"`
		} `json:"recipient"`
		Expected map[string]any `json:"expected"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	key, _ := json.Marshal(v.Private)
	if err := os.WriteFile(filepath.Join(dir, "link-send-key.json"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Agent{opt: Options{Creds: &credentials.Credentials{Principal: v.Recipient.ID}, Paths: config.Paths{ConfigDir: dir}}}
	raw, _ := json.Marshal(map[string]any{"action": "blind_fill", "request_id": v.Expected["request_id"], "envelope": v.Envelope})
	return n, string(raw)
}

func TestPrepareBlindFillOpensSDKGrantAndClearsPayload(t *testing.T) {
	n, raw := blindFillTestNode(t)
	plugin, clear, err := n.prepareBlindFillAt([]byte(raw), time.UnixMilli(1893455970000))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(plugin, &got); err != nil {
		t.Fatal(err)
	}
	if got["action"] != "blind_fill" || got["username"] != "vector-user" || got["password"] != "vector-password" || got["code"] != "123456" || got["submit"] != true {
		t.Fatal("SDK grant did not open as expected")
	}
	clear()
	if strings.Trim(string(plugin), "\x00") != "" {
		t.Fatal("plaintext plugin payload was not cleared")
	}
}

func TestPrepareBlindFillBindsRequestAndRecipient(t *testing.T) {
	n, raw := blindFillTestNode(t)
	for _, mutate := range []func(map[string]any){
		func(v map[string]any) { v["request_id"] = "different" },
		func(v map[string]any) { v["envelope"] = "not-base64" },
	} {
		var v map[string]any
		_ = json.Unmarshal([]byte(raw), &v)
		mutate(v)
		b, _ := json.Marshal(v)
		if _, _, err := n.prepareBlindFill(b); err == nil {
			t.Fatal("mismatched grant was accepted")
		}
	}
	if _, _, err := n.prepareBlindFillAt([]byte(raw), time.UnixMilli(1893456000001)); err == nil {
		t.Fatal("expired grant was accepted")
	}
	for _, bad := range []string{"http://example.org", "https://example.org/path", "https://example.org/", "https://EXAMPLE.org"} {
		if _, ok := exactHTTPOrigin(bad); ok {
			t.Fatalf("invalid origin was accepted: %s", bad)
		}
	}
}

func TestPrepareBlindFillRefusesAReusedGrant(t *testing.T) {
	n, raw := blindFillTestNode(t)
	at := time.UnixMilli(1893455970000)
	filledMu.Lock()
	filledSeen = map[string]time.Time{}
	filledMu.Unlock()
	if _, clear, err := n.prepareBlindFillAt([]byte(raw), at); err != nil {
		t.Fatal(err)
	} else {
		clear()
	}
	if _, _, err := n.prepareBlindFillAt([]byte(raw), at.Add(5*time.Second)); err == nil || !strings.Contains(err.Error(), "reused") {
		t.Fatalf("the same grant opened twice: %v", err)
	}
}

// A fill for a named browser tab (plan item 22) reaches the plugin with that tab, so the plugin fills it or nothing; a
// handle that is not one is refused before the grant is opened or claimed.
func TestPrepareBlindFillKeepsTheTabItIsFor(t *testing.T) {
	n, raw := blindFillTestNode(t)
	at := time.UnixMilli(1893455970000)
	withTab := func(tab any) []byte {
		var v map[string]any
		_ = json.Unmarshal([]byte(raw), &v)
		v["tab"] = tab
		b, _ := json.Marshal(v)
		return b
	}
	filledMu.Lock()
	filledSeen = map[string]time.Time{}
	filledMu.Unlock()
	for _, bad := range []any{"", "tab-1", "tab-ABCDEF12-1", "tab-0123abcd-1 ", 7} {
		if _, _, err := n.prepareBlindFillAt(withTab(bad), at); err == nil {
			t.Fatalf("tab %#v was accepted", bad)
		}
	}
	plugin, clear, err := n.prepareBlindFillAt(withTab("tab-0123abcd-2"), at)
	if err != nil {
		t.Fatalf("a refused tab claimed the grant, or a good tab was refused: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(plugin, &got); err != nil {
		t.Fatal(err)
	}
	clear()
	if got["tab"] != "tab-0123abcd-2" || got["password"] != "vector-password" {
		t.Fatalf("the plugin was not told which tab the fill is for: tab %#v", got["tab"])
	}
	filledMu.Lock()
	filledSeen = map[string]time.Time{}
	filledMu.Unlock()
	plugin, clear, err = n.prepareBlindFillAt([]byte(raw), at)
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	_ = json.Unmarshal(plugin, &got)
	clear()
	if _, named := got["tab"]; named {
		t.Fatal("a fill that names no tab must not name one to the plugin")
	}
}
