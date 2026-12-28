//go:build linux

// Linux only: served models run llama.cpp's Linux builds, the test stops one with syscall.Kill, and startWithPlugin
// is not built on Windows.

package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// standInLlama answers like llama.cpp's server on the port it is given: /health is 200 only while the file "ready"
// beside it exists, so the test decides when the model is ready. It writes its pid beside it.
const standInLlama = `import http.server, json, os, sys
here = os.path.dirname(os.path.abspath(__file__))
port = int(sys.argv[sys.argv.index("--port") + 1])
alias = sys.argv[sys.argv.index("--alias") + 1]
with open(os.path.join(here, "pid"), "w") as f:
    f.write(str(os.getpid()))
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass
    def do_GET(self):
        ok = os.path.exists(os.path.join(here, "ready"))
        body = json.dumps({"data": [{"id": alias}]} if self.path == "/v1/models" else {"status": "ok" if ok else "loading"}).encode()
        self.send_response(200 if ok else 503)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
`

// aiLocal is the ai plugin's capabilities in one status from Bot's side: its models and ai.local.
func aiLocal(s protocol.Status) (models string, local map[string]any) {
	caps, _ := s.Capabilities["ai"].(map[string]any)
	ai, _ := caps["ai"].(map[string]any)
	local, _ = ai["local"].(map[string]any)
	return fmt.Sprint(ai["models"]), local
}

// Plan card 15 AW-03, as Bot sees it: the ai plugin's describe is made at hello, before setup starts the model it
// serves, and status carries the last describe Link has. Once the model is ready, the next status says so and says
// whether a prompt stays here (not confirmed: no review); once it stops, status stops saying it answers. Without that,
// status kept "No model answers on this machine now" for as long as the plugin ran, and a confirmation could never
// appear through a normal start, or would stay after the model stopped.
func TestAServedModelReadyAfterHelloReachesBotsStatus(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	root, _ := filepath.Abs("../..")
	src, err := os.ReadFile(filepath.Join(root, "plugins/ai/openvibe_ai/serve.py"))
	if err != nil {
		t.Fatal(err)
	}
	build := regexp.MustCompile(`(?m)^LLAMA_BUILD = "([^"]+)"`).FindSubmatch(src)
	if build == nil {
		t.Fatal("serve.py names no LLAMA_BUILD")
	}
	says := regexp.MustCompile(`(?m)^SAYS_NONE = "([^"]+)"`).FindSubmatch(mustRead(t, filepath.Join(root, "plugins/ai/openvibe_ai/privacy.py")))
	if says == nil {
		t.Fatal("privacy.py names no SAYS_NONE")
	}
	// The pinned llama-server already unpacked and the model file already checked: nothing is downloaded.
	models := t.TempDir()
	home := filepath.Join(models, "llama.cpp", string(build[1]))
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "llama-server"), []byte("#!"+py+"\n"+standInLlama), 0o755); err != nil {
		t.Fatal(err)
	}
	weights := []byte("a stand-in for a gguf file")
	sum := sha256.Sum256(weights)
	sha := hex.EncodeToString(sum[:])
	if err := os.MkdirAll(filepath.Join(models, "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(models, "models", sha+".gguf"), weights, 0o644); err != nil {
		t.Fatal(err)
	}

	e := startWithPlugin(t, nil, false, &config.PluginConfig{
		Name:    "ai",
		Command: []string{py, "-m", "openvibe_ai"},
		Env:     map[string]string{"PYTHONPATH": filepath.Join(root, "plugins/sdk") + string(os.PathListSeparator) + filepath.Join(root, "plugins/ai")},
		Config: map[string]any{"models_dir": models,
			"serve": []any{map[string]any{"alias": "tiny", "url": "https://example.invalid/tiny.gguf", "sha256": sha, "threads": 1, "ctx": 512, "parallel": 1}}},
	})
	status := func(what string, match func(models string, local map[string]any) bool) {
		t.Helper()
		if _, err := e.conn.Expect(protocol.TypeStatus, 20*time.Second, func(m protocol.Message) bool {
			s := m.(protocol.Status)
			return len(s.Drivers) == 1 && s.Drivers[0].State == plugins.StateReady && match(aiLocal(s))
		}); err != nil {
			t.Fatalf("Bot never heard %s: %v", what, err)
		}
	}
	status("that no model answers yet", func(m string, l map[string]any) bool {
		return m == "[]" && l["says"] == string(says[1]) && l["confirmed"] == false
	})

	// Its llama-server answers now.
	if err := os.WriteFile(filepath.Join(home, "ready"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	status("that the served model answers, unconfirmed", func(m string, l map[string]any) bool {
		nc, _ := l["not_confirmed"].(map[string]any)
		return m == "[tiny]" && l["confirmed"] == false && nc["tiny"] == "no_review" && l["says"] != string(says[1])
	})

	// It stops (and its next start never becomes ready): status stops saying that it answers.
	if err := os.Remove(filepath.Join(home, "ready")); err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(mustRead(t, filepath.Join(home, "pid")))))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	status("that the stopped model no longer answers", func(m string, l map[string]any) bool {
		return m == "[]" && l["says"] == string(says[1]) && l["confirmed"] == false
	})
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
