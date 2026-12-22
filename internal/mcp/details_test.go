package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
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
			if d.Action != want[i] || len(d.Data) == 0 || len(d.Policy) == 0 || len(d.Kept) == 0 {
				t.Fatalf("%s: %+v", scope, d)
			}
		}
		if !strings.Contains(got.Grant, "scope "+scope) || got.Version != DetailsVersion || got.Transport.MaxBodyBytes == 0 {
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
	if d.Scope != "computer" || len(d.Actions) != 1 || d.Actions[0].Action != "exec" || d.Actions[0].Switch != "terminal" || d.Level == "" ||
		d.Version != DetailsVersion || d.Actions[0].Data["$id"] != "openvibe-link:machine_use/computer.exec@2" {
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

// every operation of every scope, described one at a time.
func everyDetail(t *testing.T) map[string]Detail {
	t.Helper()
	out := map[string]Detail{}
	for _, scope := range scopeField["enum"].([]string) {
		for _, action := range access.Actions(scope) {
			got, err := Describe(scope, action)
			if err != nil || len(got.Actions) != 1 {
				t.Fatalf("%s %s: %+v %v", scope, action, got, err)
			}
			out[scope+" "+action] = got.Actions[0]
		}
	}
	return out
}

func property(t *testing.T, d Detail, name string) map[string]any {
	t.Helper()
	p, ok := d.Data["properties"].(map[string]any)[name].(map[string]any)
	if !ok {
		t.Fatalf("%s has no data.%s", d.Action, name)
	}
	return p
}

// Every operation declares its data as a versioned JSON Schema that names each field it takes, and the declaration is
// not changed by being asked for.
func TestDetailsDeclareAVersionedContract(t *testing.T) {
	for key, d := range everyDetail(t) {
		scope, action, _ := strings.Cut(key, " ")
		if d.Data["$schema"] != "https://json-schema.org/draft/2020-12/schema" || d.Data["$id"] != "openvibe-link:machine_use/"+key[:len(scope)]+"."+action+"@2" ||
			!strings.HasSuffix(d.Contract, "@2") || d.Data["type"] != "object" || d.Data["additionalProperties"] != false {
			t.Fatalf("%s: not a versioned schema: %+v", key, d)
		}
		props, _ := d.Data["properties"].(map[string]any)
		if len(props) == 0 {
			t.Fatalf("%s: declares no fields", key)
		}
		for name, p := range props {
			if _, ok := p.(map[string]any)["type"]; !ok {
				t.Fatalf("%s: data.%s has no type", key, name)
			}
		}
		for _, name := range d.Data["required"].([]string) {
			if _, ok := props[name]; !ok {
				t.Fatalf("%s: requires data.%s, which it does not declare", key, name)
			}
		}
		if scope == "computer" && !reflect.DeepEqual(property(t, d, "level")["enum"], []string{"observe", "ask", "trusted", "full"}) {
			t.Fatalf("%s: data.level is not declared", key)
		}
		if _, err := json.Marshal(d); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if _, ok := details[scope][action].Data["$id"]; ok {
			t.Fatalf("%s: describing it changed the declaration", key)
		}
	}
	all := everyDetail(t)
	if run := all["worker run"]; run.Follows != "platform.job@1" || !reflect.DeepEqual(property(t, run, "class")["enum"], protocol.RuntimeClasses) {
		t.Fatalf("worker run: %+v", run)
	}
	if ds := all["desk desk.stream"]; ds.Follows != "live.agent-stream@1" || property(t, ds, "visibility")["default"] != "private" ||
		!reflect.DeepEqual(property(t, ds, "visibility")["enum"], []string{"private", "unlisted", "public"}) {
		t.Fatalf("desk.stream: %+v", ds)
	}
	if offer := all["send offer"]; property(t, offer, "envelope")["maxLength"] != access.SendMaxEnvelope {
		t.Fatalf("send offer: %+v", offer)
	}
	if exec := all["computer exec"]; property(t, exec, "argv")["maxItems"] != 64 || property(t, exec, "stdin")["maxLength"] != 65536 {
		t.Fatalf("computer exec: %+v", exec)
	}
}

// The relay's limits are the ones it enforces, and each stream operation says what it really checks: switches and
// settings, the level it needs (none), where it publishes, and what start and stop do apart.
func TestDetailsTransportAndPolicy(t *testing.T) {
	got, err := Describe("screen", "")
	if err != nil {
		t.Fatal(err)
	}
	tr := got.Transport
	if tr.MaxDataBytes != access.RelayMaxData || tr.MaxBodyBytes != access.RelayMaxBody || tr.MaxAnswerBytes != access.RelayMaxFrame ||
		tr.OpenSeconds != int(access.RelayOpenWait/time.Second) || tr.AnswerSeconds != int(access.RelayAnswerWait/time.Second) || tr.MaxLineBytes != maxLine {
		t.Fatalf("transport: %+v", tr)
	}
	// Serve reads a line of maxLine bytes and refuses a longer one.
	long := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("x", maxLine) + `"}}` + "\n"
	if err := Serve(strings.NewReader(long), &bytes.Buffer{}, nil); err == nil {
		t.Fatal("a line longer than max_line_bytes was read")
	}
	all := everyDetail(t)
	policy := func(key string) string { return strings.Join(all[key].Policy, " | ") }
	for key, want := range map[string][]string{
		"screen screen_stream": {"allow_screen_stream", "no level check", "observe included", "whip_url", "replaces the one running, the owner's own included", "stop ends whichever"},
		"desk desk.stream":     {"allow_desk_stream", "allow_screen_stream", "no level check", "observe included", "public", "OpenVibe.Live", "stop, status and curtain"},
		"desk desk":            {"status and list read", "start and stop need the target's desks (allow_desk) and act"},
		"send offer":           {fmt.Sprintf("LAN for %d seconds", int(access.SendLANWait/time.Second)), "Link Send"},
		"worker run":           {"plan logins", "acceptance, not its result"},
	} {
		for _, w := range want {
			if !strings.Contains(policy(key), w) {
				t.Fatalf("%s policy lacks %q: %s", key, w, policy(key))
			}
		}
	}
	window := fmt.Sprintf("%d seconds to finish", protocol.DefaultComputerMS/1000)
	for key, d := range all {
		if commandOperation(key) && !strings.Contains(strings.Join(d.Limits, " "), window) && key != "screen screen_stream" && key != "desk desk.stream" {
			t.Fatalf("%s: limits do not say the target's %s window: %v", key, window, d.Limits)
		}
	}
	if limits := strings.Join(all["send offer"].Limits, " "); !strings.Contains(limits, fmt.Sprint(access.RelayMaxBody)) || !strings.Contains(limits, fmt.Sprint(access.SendMaxEnvelope)) {
		t.Fatalf("send offer limits: %s", limits)
	}
}

func commandOperation(key string) bool {
	scope, _, _ := strings.Cut(key, " ")
	return scope == "screen" || scope == "desk" || scope == "computer"
}

// No operation claims that nothing is kept: each names what stays behind, where and until when, including the answers
// and job receipts the target keeps.
func TestDetailsSayWhatIsKept(t *testing.T) {
	where := map[string]bool{OnTargetMemory: true, OnTargetDisk: true, OnTargetLog: true, OnCallerMemory: true, OnBot: true, OnLive: true, OnStreamURL: true}
	for key, d := range everyDetail(t) {
		raw, _ := json.Marshal(d)
		if lower := strings.ToLower(string(raw)); strings.Contains(lower, "neither link stores") || strings.Contains(lower, "nothing is kept") {
			t.Fatalf("%s claims nothing is kept: %s", key, raw)
		}
		if len(d.Kept) < 2 {
			t.Fatalf("%s keeps nothing: %+v", key, d.Kept)
		}
		cached := false
		for _, k := range d.Kept {
			if k.What == "" || k.Until == "" || !where[k.Where] {
				t.Fatalf("%s: %+v", key, k)
			}
			cached = cached || (k.Where == OnTargetMemory && strings.Contains(k.What, "answer, with its data"))
		}
		if cached != commandOperation(key) {
			t.Fatalf("%s: answer cache listed %v", key, cached)
		}
	}
	all := everyDetail(t)
	has := func(key, where, what string) Kept {
		for _, k := range all[key].Kept {
			if k.Where == where && strings.Contains(k.What, what) {
				return k
			}
		}
		t.Fatalf("%s does not say %q is kept in %s: %+v", key, what, where, all[key].Kept)
		return Kept{}
	}
	if k := has("worker run", OnTargetMemory, "job_exit"); k.Max == 0 {
		t.Fatalf("worker run: %+v", k)
	}
	has("worker run", OnBot, "output frames")
	has("worker run", OnTargetDisk, "Codes")
	if k := has("agent task", OnTargetDisk, "the task"); k.Seconds != int(access.InboxKeep/time.Second) {
		t.Fatalf("agent task: %+v", k)
	}
	has("send offer", OnTargetMemory, "sealed item")
	has("desk desk.stream", OnLive, "snapshot")
	has("screen screen_stream", OnStreamURL, "live")
	has("computer exec", OnTargetLog, "program and its arguments")
}
