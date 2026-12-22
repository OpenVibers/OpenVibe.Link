package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
)

// Every scope machine_use takes has details, and they list exactly the operations the relay lets through.
func TestDetailsListWhatTheRelayAllows(t *testing.T) {
	scopes := scopeField["enum"].([]string)
	if len(details) != len(scopes) {
		t.Fatalf("details for %d scopes, machine_use takes %d", len(details), len(scopes))
	}
	for _, scope := range scopes {
		got, err := Describe(scope, "")
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		want := access.Actions(scope)
		if len(want) == 0 || len(got.Actions) != len(want) || len(details[scope]) != len(want) {
			t.Fatalf("%s: details %v, relay %v", scope, got.Actions, want)
		}
		for i, d := range got.Actions {
			if d.Action != want[i] || d.Data == "" || d.Gate == "" {
				t.Fatalf("%s: %+v", scope, d)
			}
		}
		if !strings.Contains(got.Grant, "scope "+scope) || got.Kept == "" {
			t.Fatalf("%s: %+v", scope, got)
		}
		if (scope == "computer") != (got.Level != "") {
			t.Fatalf("%s level: %q", scope, got.Level)
		}
	}
	if _, err := Describe("computer", "drive"); err == nil {
		t.Fatal("an operation the relay refuses was described")
	}
	if _, err := Describe("admin", ""); err == nil {
		t.Fatal("an unknown scope was described")
	}
}

// machine_use_details is answered by the binary itself, one operation at a time, and never reaches the local Link.
func TestDetailsAnsweredWithoutTheLink(t *testing.T) {
	call := func(caller Caller, args string) string {
		var out bytes.Buffer
		input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"machine_use_details","arguments":` + args + `}}` + "\n"
		if err := Serve(strings.NewReader(input), &out, caller); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	f := &fakeCaller{}
	got := call(f, `{"scope":"computer","action":"exec"}`)
	if f.name != "" {
		t.Fatalf("forwarded to the Link: %s", f.name)
	}
	var answer struct {
		Result struct {
			Structured struct {
				Data Details `json:"data"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(got), &answer) != nil {
		t.Fatal(got)
	}
	d := answer.Result.Structured.Data
	if d.Scope != "computer" || len(d.Actions) != 1 || d.Actions[0].Action != "exec" || !strings.Contains(d.Actions[0].Gate, "terminal switch") || d.Level == "" {
		t.Fatalf("exec details: %s", got)
	}
	if got := call(nil, `{"scope":"desk"}`); !strings.Contains(got, `"action":"desk.stream"`) || strings.Contains(got, "isError") {
		t.Fatalf("without a Link: %s", got)
	}
	if got := call(f, `{"scope":"screen","action":"exec"}`); !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "no action exec") {
		t.Fatalf("wrong scope: %s", got)
	}
	if got := call(f, `{"action":"exec"}`); !strings.Contains(got, "missing scope") {
		t.Fatalf("no scope: %s", got)
	}
}
