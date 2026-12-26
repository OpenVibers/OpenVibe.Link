package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
)

func TestMCPInstallOffersAndPrintedConfigs(t *testing.T) {
	for _, cli := range []string{"claude", "codex", "muse", "opencode"} {
		t.Run(cli, func(t *testing.T) {
			var printed bytes.Buffer
			if err := printMCPConfig(&globals{}, cli, &printed); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(printed.String(), "openvibe-link") || !strings.Contains(printed.String(), "--agent") {
				t.Fatalf("config: %s", printed.String())
			}
			var offered bytes.Buffer
			if err := installMCP(&globals{}, cli, strings.NewReader("n\n"), &offered); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(offered.String(), "[y/N]") || !strings.Contains(offered.String(), "Nothing changed") {
				t.Fatalf("offer: %s", offered.String())
			}
		})
	}
}

func TestMCPStdioUsesTheLocalSocket(t *testing.T) {
	g := reviewSocket(t, func(r localctl.Request) localctl.Response {
		if r.Cmd != localctl.CmdMCP || r.Agent != "codex" {
			return localctl.Response{Error: "wrong local command"}
		}
		if r.ID == "agents_list" {
			return localctl.Response{OK: true, Data: json.RawMessage(`{"agents":[{"id":"agt_01J8Z4M2Q0R7T9YV3K6N8P1W2X","name":"Codex","status":"online"}]}`)}
		}
		return localctl.Response{Error: "no active grant for this machine and scope"}
	})
	call := func(name, args string) string {
		t.Helper()
		input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}` + "\n"
		var out bytes.Buffer
		if err := mcpCommand(g, nil, "codex", strings.NewReader(input), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := call("agents_list", `{}`); !strings.Contains(got, `agt_01J8Z4M2Q0R7T9YV3K6N8P1W2X`) {
		t.Fatalf("agents_list: %s", got)
	}
	if got := call("machine_use", `{"machine":"lnk_01J8Z4M2Q0R7T9YV3K6N8P1W2Z","scope":"screen","action":"screen","data":{}}`); !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "no active grant") {
		t.Fatalf("refusal: %s", got)
	}
}

func TestMCPBatchFollowsTheConfigSwitch(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	calls := func() string { mu.Lock(); defer mu.Unlock(); return strings.Join(seen, ",") }
	g := reviewSocket(t, func(r localctl.Request) localctl.Response {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.ID)
		return localctl.Response{OK: true, Data: json.RawMessage(`{"ok":true}`)}
	})
	batch := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"machine_use_batch","arguments":{"machine":"lnk_01J8Z4M2Q0R7T9YV3K6N8P1W2Z","steps":[{"scope":"screen","action":"screen"},{"scope":"screen","action":"screen"}]}}}` + "\n"
	serve := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := mcpCommand(g, nil, "codex", strings.NewReader(batch), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := serve(); !strings.Contains(got, "unknown tool") || calls() != "" {
		t.Fatalf("off by default: %s, calls %s", got, calls())
	}
	cfg := config.Default()
	cfg.MCPBatch = true
	if err := config.Save(g.paths.ConfigFile(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := serve(); !strings.Contains(got, `\"ran\":2`) || calls() != "machine_use,machine_use" {
		t.Fatalf("switched on: %s, calls %s", got, calls())
	}
}

// Plan item 13: a new MCP process offers a desk for screen_stream, but the running Link may be older (the binary was
// updated, the service not restarted). That Link relays machine_use without asking the target, and an older target
// drops the desk and streams its owner's own screen. So a start that names a desk goes to the socket under a name
// only a current Link runs; an older one refuses it and nothing is relayed. Everything else keeps machine_use.
func TestMCPDeskStreamStartNeedsALinkThatAsksTheTarget(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	calls := func() string { mu.Lock(); defer mu.Unlock(); s := strings.Join(seen, ","); seen = nil; return s }
	current := false
	g := reviewSocket(t, func(r localctl.Request) localctl.Response {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.ID)
		// origin/main's mcpControl: machine_use relays at once; any other name is "unknown MCP tool".
		if r.ID == "machine_use" || (current && r.ID == "machine_use_desk") {
			return localctl.Response{OK: true, Data: json.RawMessage(`{"streaming":true}`)}
		}
		return localctl.Response{Error: "unknown MCP tool"}
	})
	cfg := config.Default()
	cfg.MCPBatch = true
	if err := config.Save(g.paths.ConfigFile(), cfg); err != nil {
		t.Fatal(err)
	}
	serve := func(name, args string) string {
		t.Helper()
		input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}` + "\n"
		var out bytes.Buffer
		if err := mcpCommand(g, nil, "codex", strings.NewReader(input), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	use := func(data string) string {
		return `{"machine":"lnk_01J8Z4M2Q0R7T9YV3K6N8P1W2Z","scope":"screen","action":"screen_stream","data":` + data + `}`
	}
	start := `{"action":"start","desk":"private","whip_url":"https://live.example/whip","publish_key":"k"}`
	for _, data := range []string{start, `{"action":"start","Desk":"desk-a","whip_url":"https://live.example/whip","publish_key":"k"}`} {
		if got := serve("machine_use", use(data)); !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "nothing was started") {
			t.Fatalf("a desk start through an older running Link: %s", got)
		}
		if got := calls(); got != "machine_use_desk" {
			t.Fatalf("a desk start reached the older running Link as %q, want only machine_use_desk (which it refuses)", got)
		}
	}
	batch := `{"machine":"lnk_01J8Z4M2Q0R7T9YV3K6N8P1W2Z","steps":[{"scope":"screen","action":"screen_stream","data":` + start + `}]}`
	if got := serve("machine_use_batch", batch); !strings.Contains(got, "nothing was started") || !strings.Contains(got, `\"ran\":1`) {
		t.Fatalf("a desk start in a batch through an older running Link: %s", got)
	}
	if got := calls(); got != "machine_use_desk" {
		t.Fatalf("a batch's desk start reached the older running Link as %q", got)
	}
	// A desk given twice (a map reads the null last, main; the target's struct keeps private) is refused before a
	// socket name is chosen: nothing reaches the running Link, alone or in a batch.
	twice := `{"action":"start","desk":"private","desk":null,"whip_url":"https://live.example/whip","publish_key":"k"}`
	for _, data := range []string{twice, `{"action":"start","desk":"private","DESK":null}`, `{"action":"start","desk":"private","de\u017fk":null}`} {
		if got := serve("machine_use", use(data)); !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "gives desk more than once") {
			t.Fatalf("%s through an older running Link: %s", data, got)
		}
		if got := calls(); got != "" {
			t.Fatalf("%s reached the running Link as %q", data, got)
		}
	}
	batch = `{"machine":"lnk_01J8Z4M2Q0R7T9YV3K6N8P1W2Z","steps":[{"scope":"screen","action":"screen_stream","data":` + twice + `}]}`
	if got := serve("machine_use_batch", batch); !strings.Contains(got, "gives desk more than once") {
		t.Fatalf("a batch's desk given twice: %s", got)
	}
	if got := calls(); got != "" {
		t.Fatalf("a batch's desk given twice reached the running Link as %q", got)
	}
	// The person's own screen, and any stop, go as before: every running Link takes them.
	for _, data := range []string{`{"action":"start","whip_url":"https://live.example/whip","publish_key":"k"}`,
		`{"action":"start","desk":"main","whip_url":"https://live.example/whip","publish_key":"k"}`,
		`{"action":"stop","desk":"private"}`} {
		if got := serve("machine_use", use(data)); strings.Contains(got, `"isError":true`) {
			t.Fatalf("%s: %s", data, got)
		}
		if got := calls(); got != "machine_use" {
			t.Fatalf("%s went as %q", data, got)
		}
	}
	// A current running Link takes the desk start (and asks the target before it starts anything).
	mu.Lock()
	current = true
	mu.Unlock()
	if got := serve("machine_use", use(start)); strings.Contains(got, `"isError":true`) || calls() != "machine_use_desk" {
		t.Fatalf("a desk start through a current running Link: %s", got)
	}
}
