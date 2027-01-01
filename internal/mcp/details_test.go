package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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
		d.Version != DetailsVersion || d.Actions[0].Data["$id"] != "openvibe-link:machine_use/computer.exec@"+detailsRev {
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
		if d.Data["$schema"] != "https://json-schema.org/draft/2020-12/schema" || d.Data["$id"] != "openvibe-link:machine_use/"+key[:len(scope)]+"."+action+"@"+detailsRev ||
			!strings.HasSuffix(d.Contract, "@"+detailsRev) || d.Data["type"] != "object" || d.Data["additionalProperties"] != false {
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
	if tr.MaxDataBytes != access.RelayMaxData || tr.MaxBodyBytes != access.RelayMaxBody || tr.MaxAnswerFrameBytes != access.RelayMaxFrame || tr.MaxAnswerDataBytes != protocol.MaxAckData ||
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
		"screen screen_stream": {"allow_screen_stream", "no level check", "observe included", "whip_url", "replaces the one running, the owner's own included", "except one the person took a desk over from", "stop ends whichever"},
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
			if k.What == "" || k.Expires == "" || k.Retained == "" || !where[k.Where] {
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
	if k := has("agent task", OnTargetDisk, "the task"); k.ExpiresSeconds != int(access.InboxKeep/time.Second) {
		t.Fatalf("agent task: %+v", k)
	}
	has("send offer", OnTargetMemory, "sealed item")
	has("desk desk.stream", OnLive, "snapshot")
	has("screen screen_stream", OnStreamURL, "live")
	has("computer exec", OnTargetLog, "program and its arguments")
}

// ---- a JSON Schema (2020-12) evaluator for the keywords the details use, run on the JSON an agent receives ----

func schemaJSON(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// compactBytes is the length of v's compact JSON text, without HTML escapes.
func compactBytes(v any) int {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return buf.Len() - 1
}

func valid(s map[string]any, v any) bool {
	switch s["type"] {
	case "object":
		if _, ok := v.(map[string]any); !ok {
			return false
		}
	case "string":
		if _, ok := v.(string); !ok {
			return false
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return false
		}
	case "array":
		if _, ok := v.([]any); !ok {
			return false
		}
	case "integer":
		if n, ok := v.(float64); !ok || n != float64(int64(n)) {
			return false
		}
	}
	if values, ok := s["enum"].([]any); ok {
		found := false
		for _, e := range values {
			found = found || reflect.DeepEqual(e, v)
		}
		if !found {
			return false
		}
	}
	if c, ok := s["const"]; ok && !reflect.DeepEqual(c, v) {
		return false
	}
	if obj, ok := v.(map[string]any); ok {
		props, _ := s["properties"].(map[string]any)
		for name, p := range props {
			if value, present := obj[name]; present && !valid(p.(map[string]any), value) {
				return false
			}
		}
		if s["additionalProperties"] == false {
			for name := range obj {
				if _, declared := props[name]; !declared {
					return false
				}
			}
		}
		required, _ := s["required"].([]any)
		for _, name := range required {
			if _, present := obj[name.(string)]; !present {
				return false
			}
		}
		if deps, ok := s["dependentRequired"].(map[string]any); ok {
			for name, needs := range deps {
				if _, present := obj[name]; present {
					for _, other := range needs.([]any) {
						if _, there := obj[other.(string)]; !there {
							return false
						}
					}
				}
			}
		}
		if max, ok := s[MaxBytes].(float64); ok && compactBytes(obj) > int(max) {
			return false
		}
	}
	if str, ok := v.(string); ok {
		if min, ok := s["minLength"].(float64); ok && utf8.RuneCountInString(str) < int(min) {
			return false
		}
		if max, ok := s["maxLength"].(float64); ok && utf8.RuneCountInString(str) > int(max) {
			return false
		}
		if max, ok := s[MaxBytes].(float64); ok && len(str) > int(max) {
			return false
		}
		if re, ok := s["pattern"].(string); ok && !regexp.MustCompile(re).MatchString(str) {
			return false
		}
	}
	if n, ok := v.(float64); ok {
		if min, ok := s["minimum"].(float64); ok && n < min {
			return false
		}
		if max, ok := s["maximum"].(float64); ok && n > max {
			return false
		}
	}
	if items, ok := v.([]any); ok {
		if min, ok := s["minItems"].(float64); ok && len(items) < int(min) {
			return false
		}
		if max, ok := s["maxItems"].(float64); ok && len(items) > int(max) {
			return false
		}
		prefix, _ := s["prefixItems"].([]any)
		for i, item := range items {
			if i < len(prefix) {
				if !valid(prefix[i].(map[string]any), item) {
					return false
				}
			} else if each, ok := s["items"].(map[string]any); ok && !valid(each, item) {
				return false
			}
		}
	}
	if parts, ok := s["allOf"].([]any); ok {
		for _, p := range parts {
			if !valid(p.(map[string]any), v) {
				return false
			}
		}
	}
	if parts, ok := s["anyOf"].([]any); ok {
		found := false
		for _, p := range parts {
			found = found || valid(p.(map[string]any), v)
		}
		if !found {
			return false
		}
	}
	if parts, ok := s["oneOf"].([]any); ok {
		matched := 0
		for _, p := range parts {
			if valid(p.(map[string]any), v) {
				matched++
			}
		}
		if matched != 1 {
			return false
		}
	}
	if not, ok := s["not"].(map[string]any); ok && valid(not, v) {
		return false
	}
	if cond, ok := s["if"].(map[string]any); ok {
		if then, ok := s["then"].(map[string]any); ok && valid(cond, v) && !valid(then, v) {
			return false
		}
	}
	return true
}

func dataSchema(t *testing.T, scope, action string) map[string]any {
	t.Helper()
	got, err := Describe(scope, action)
	if err != nil {
		t.Fatal(err)
	}
	return schemaJSON(t, got.Actions[0].Data).(map[string]any)
}

func decode(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return v
}

// The data schemas say what the target refuses, field by field and by the conditions between fields (what one action
// needs, what it refuses), and count each limit in the unit the target counts; the states name pending, closed and
// timed-out apart; and each kept thing tells its expiry from its real retention, as the inbox shows.
func TestDetailsSchemaStatusRetentionParity(t *testing.T) {
	// 1. The conditions between fields, each as the target's check decides it (named on the right).
	for _, c := range []struct {
		scope, action, data string
		ok                  bool
	}{
		{"screen", "screen_stream", `{"action":"stop"}`, true},
		{"screen", "screen_stream", `{"action":"start"}`, false},                                        // checkScreenURL("")
		{"screen", "screen_stream", `{"action":"start","whip_url":"https://live.example/whip"}`, false}, // publish_key is required
		{"screen", "screen_stream", `{"action":"start","whip_url":"https://live.example/whip","publish_key":"k"}`, true},
		{"screen", "screen_stream", `{"action":"start","whip_url":"https://live.example/whip","publish_key":"k","desk":"desk-a"}`, true},  // the core passes the desk on
		{"screen", "screen_stream", `{"action":"start","whip_url":"https://live.example/whip","publish_key":"k","desk":"Desk A"}`, false}, // screenDesk
		{"desk", "desk", `{"action":"status","level":"ask"}`, false},                                                                      // the plugin's KNOWN_FIELDS["desk"]: desk takes no level
		{"desk", "desk", `{"action":"start","profile":"work"}`, false},                                                                    // desk is private when left out: "the private desk keeps its own profile"
		{"desk", "desk", `{"action":"start","desk":"private","profile":"work"}`, false},
		{"desk", "desk", `{"action":"start","desk":"desk-a","profile":"work"}`, true},
		{"desk", "desk", `{"action":"start"}`, true},
		{"desk", "desk", `{"action":"list"}`, true},
		{"computer", "exec", `{"argv":[""]}`, false}, // "not argv[0]"
		{"computer", "exec", `{"argv":["ls",""]}`, true},
		{"computer", "exec", `{"argv":["xterm"],"detach":true}`, false}, // "detach is for a desk only"
		{"computer", "exec", `{"argv":["xterm"],"detach":true,"desk":"main"}`, false},
		{"computer", "exec", `{"argv":["xterm"],"detach":true,"desk":"desk-a"}`, true},
		{"computer", "exec", `{"argv":["cat"],"detach":true,"desk":"desk-a","stdin":"x"}`, false}, // "a detached program takes no stdin"
		{"computer", "exec", `{"argv":["cat"],"detach":false,"stdin":"x"}`, true},
		{"computer", "fs", `{"op":"write","path":"/tmp/a"}`, false}, // "content_b64 is base64 text"
		{"computer", "fs", `{"op":"write","path":"/tmp/a","content_b64":"aGk="}`, true},
		{"computer", "fs", `{"op":"read","path":"/tmp/a"}`, true},
		{"computer", "fs", `{"op":"mkdir","path":"/tmp/d"}`, true},
		{"computer", "input", `{"action":"click"}`, false}, // "click needs x and y"
		{"computer", "input", `{"action":"click","x":1}`, false},
		{"computer", "input", `{"action":"click","x":1,"y":2}`, true},
		{"computer", "input", `{"action":"click","target":"Save"}`, true},
		{"computer", "input", `{"action":"click","target":"Save","x":1,"y":2}`, false},        // "give target or x and y, not both"
		{"computer", "input", `{"action":"click","x":1,"y":2,"width":100}`, false},            // "width and height come together"
		{"computer", "input", `{"action":"click","x":1,"y":2,"width":100,"height":50}`, true}, //
		{"computer", "input", `{"action":"type","text":"a","target":"Save"}`, false},          // "target is for move, click, …"
		{"computer", "input", `{"action":"scroll"}`, false},                                   // "scroll needs dy"
		{"computer", "input", `{"action":"scroll","dy":0}`, false},                            //
		{"computer", "input", `{"action":"scroll","dy":3}`, true},                             //
		{"computer", "input", `{"action":"scroll","dy":3,"x":5}`, false},                      // "scroll needs x and y"
		{"computer", "input", `{"action":"scroll","dy":3,"x":5,"y":6,"width":9}`, false},      //
		{"computer", "input", `{"action":"scroll","dy":3,"x":5,"y":6}`, true},                 //
		{"computer", "input", `{"action":"type"}`, false},                                     // "text is 1 to 2000 characters"
		{"computer", "input", `{"action":"type","text":"hi"}`, true},                          //
		{"computer", "input", `{"action":"key"}`, false},                                      // "keys is one key or chord"
		{"computer", "input", `{"action":"key","keys":"ctrl+s"}`, true},                       //
		{"computer", "browser", `{"action":"open"}`, false},                                   // _browser_url(None)
		{"computer", "browser", `{"action":"open","url":"https://example.com","copilot":true}`, true},
		{"computer", "browser", `{"action":"page_check"}`, false},
		{"computer", "browser", `{"action":"click"}`, false}, // "click takes a selector, or the text …"
		{"computer", "browser", `{"action":"click","selector":"#go"}`, true},
		{"computer", "browser", `{"action":"click","text":"Sign in"}`, true},
		{"computer", "browser", `{"action":"click","text":"` + strings.Repeat("a", 201) + `"}`, false}, // "(at most 200 characters)"
		{"computer", "browser", `{"action":"fill","selector":"#q"}`, false},                            // "text is at most 2000 characters"
		{"computer", "browser", `{"action":"fill","text":"x"}`, false},                                 // "fill takes the selector of the field"
		{"computer", "browser", `{"action":"fill","selector":"#q","text":""}`, true},
		{"computer", "browser", `{"action":"press"}`, false}, // key not in KEY_CODES
		{"computer", "browser", `{"action":"press","key":"Enter"}`, true},
		{"computer", "browser", `{"action":"blind_fill","request_id":"fr_abcdefghijklmnop"}`, false}, // DecodeEnvelope("")
		{"computer", "browser", `{"action":"blind_fill","request_id":"fr_abcdefghijklmnop","envelope":"e"}`, true},
		{"computer", "browser", `{"action":"blind_fill","request_id":"fr_abcdefghijklmnop","envelope":"e","copilot":true}`, false}, // copilot covers no blind_fill
		{"computer", "browser", `{"action":"profile_export"}`, false},                                                              // "Saved sign-ins belong to a private desk"
		{"computer", "browser", `{"action":"profile_export","desk":"private"}`, true},
		{"computer", "browser", `{"action":"profile_import","desk":"private"}`, false}, // "Invalid saved sign-ins"
		{"computer", "browser", `{"action":"profile_import","desk":"private","profile":{}}`, true},
		{"computer", "browser", `{"action":"profile_sign_out","desk":"desk-a"}`, false}, // "Invalid site"
		{"computer", "browser", `{"action":"profile_sign_out","desk":"desk-a","site":"example.com"}`, true},
		{"computer", "browser", `{"action":"read","copilot":true}`, true},
	} {
		if got := valid(dataSchema(t, c.scope, c.action), decode(t, c.data)); got != c.ok {
			t.Errorf("%s %s %s: the schema says valid=%v, the target %v", c.scope, c.action, c.data, got, c.ok)
		}
	}

	// worker run: the schema decides each job as protocol.JobRequest.Check, the target's own check, does.
	run := dataSchema(t, "worker", "run")
	for _, job := range []string{
		`{"id":"job_01JAB2C3D4E5F6G7H8J9K00960","class":"function","args":{},"ttl_ms":1000,"limits":{"wall_ms":1,"cpu_ms":1,"mem_bytes":1}}`,
		`{"id":"job_01JAB2C3D4E5F6G7H8J9K00960","class":"code","args":{},"ttl_ms":1000,"limits":{"wall_ms":1,"cpu_ms":1,"mem_bytes":1}}`,
		`{"id":"job_01JAB2C3D4E5F6G7H8J9K00960","class":"function","artifact":{"name":"thumbnail","version":"1.2.0"},"args":{},"ttl_ms":1000,"limits":{"wall_ms":1,"cpu_ms":1,"mem_bytes":1}}`,
		`{"id":"job_01JAB2C3D4E5F6G7H8J9K00960","class":"linux","args":{},"ttl_ms":1000,"limits":{"wall_ms":1,"cpu_ms":1,"mem_bytes":1}}`,
	} {
		var j protocol.Job
		if err := json.Unmarshal([]byte(job), &j); err != nil {
			t.Fatal(err)
		}
		fault, _ := protocol.JobRequest{Job: j}.Check(protocol.RuntimeClasses)
		if got := valid(run, decode(t, job)); got != (fault == "") {
			t.Errorf("worker run %s: the schema says valid=%v, the target's check %q", job, got, fault)
		}
	}

	// 2. Byte limits are counted in bytes where the target counts bytes: a text within maxLength characters but over
	// the target's bytes is refused by the schema too, the way the target refuses it.
	inbox, err := access.OpenInbox(filepath.Join(t.TempDir(), "inbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := dataSchema(t, "agent", "task")
	for i, n := range []int{access.TaskTextMax / 2, access.TaskTextMax/2 + 1} {
		text := strings.Repeat("é", n) // 2 bytes each: n characters, 2n bytes
		raw := fmt.Sprintf(`{"id":"tsk_%d","to":"agt_1","from":"agt_2","on_behalf_of":"usr_1","thread":"thr_1","message":{"parts":[{"type":"text","text":%q}]}}`, i, text)
		var tk access.Task
		if err := json.Unmarshal([]byte(raw), &tk); err != nil {
			t.Fatal(err)
		}
		targetTakes := inbox.Add(tk) == nil
		if got := valid(task, decode(t, raw)); got != targetTakes || targetTakes != (2*n <= access.TaskTextMax) {
			t.Errorf("agent task text of %d characters, %d bytes: schema valid=%v, inbox takes it %v", n, 2*n, got, targetTakes)
		}
	}
	for _, c := range []struct {
		scope, action, field string
		max                  int
	}{
		{"agent", "task", "", access.TaskMaxBytes},
		{"send", "offer", "envelope", access.SendMaxEnvelope},
		{"screen", "screen_stream", "whip_url", 2048},
		{"screen", "screen_stream", "publish_key", 256},
		{"computer", "exec", "stdin", 65536},
		{"computer", "browser", "envelope", 16384},
		{"computer", "browser", "profile", 47000},
		{"desk", "desk.stream", "title", 200},
	} {
		s := dataSchema(t, c.scope, c.action)
		if c.field != "" {
			s = s["properties"].(map[string]any)[c.field].(map[string]any)
		}
		if s[MaxBytes] != float64(c.max) {
			t.Errorf("%s %s %s: %s is %v, the target counts %d bytes", c.scope, c.action, c.field, MaxBytes, s[MaxBytes], c.max)
		}
		if s["type"] == "string" && s["maxLength"] != float64(c.max) {
			t.Errorf("%s %s %s: maxLength %v next to %d bytes", c.scope, c.action, c.field, s["maxLength"], c.max)
		}
	}
	over := strings.Repeat("é", access.SendMaxEnvelope/2+1)
	if valid(dataSchema(t, "send", "offer"), map[string]any{"envelope": over}) {
		t.Error("send offer: an envelope over the target's bytes passed the schema")
	}
	if !valid(dataSchema(t, "send", "offer"), map[string]any{"envelope": strings.Repeat("a", access.SendMaxEnvelope)}) {
		t.Error("send offer: an envelope of exactly the target's bytes was refused")
	}
	stdin := strings.Repeat("é", 32769) // 32,769 characters, 65,538 bytes
	if valid(dataSchema(t, "computer", "exec"), map[string]any{"argv": []any{"cat"}, "stdin": stdin}) {
		t.Error("exec: stdin over 65536 bytes passed the schema")
	}
	// tools/list's own string limits are bytes too, as validate checks them.
	for _, tool := range Tools {
		for name, p := range tool.InputSchema["properties"].(map[string]any) {
			def := p.(map[string]any)
			if max, ok := def["maxLength"]; ok && def[MaxBytes] != max {
				t.Errorf("%s.%s: maxLength %v without the same %s", tool.Name, name, max, MaxBytes)
			}
		}
	}
	if err := validate("agent_reply", json.RawMessage(fmt.Sprintf(`{"task":"tsk_1","text":%q}`, strings.Repeat("é", access.TaskTextMax/2+1)))); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("agent_reply text over %d bytes: %v", access.TaskTextMax, err)
	}
	if err := validate("agent_reply", json.RawMessage(fmt.Sprintf(`{"task":"tsk_1","text":%q}`, strings.Repeat("é", access.TaskTextMax/2)))); err != nil {
		t.Errorf("agent_reply text of %d bytes: %v", access.TaskTextMax, err)
	}
	if got, _ := Describe("agent", "task"); !strings.Contains(got.Units, "characters") || !strings.Contains(got.Units, MaxBytes) {
		t.Errorf("units: %q", got.Units)
	}

	// 3. States: what an operation leaves waiting is told as pending, closed and timed out, apart; and each way a call
	// ends is its own outcome, with whether the operation ran.
	phases := []string{PhasePending, PhaseClosed, PhaseTimedOut}
	all := everyDetail(t)
	for _, key := range []string{"agent task", "send offer", "worker run", "screen screen_stream"} {
		states := all[key].States
		if len(states) != len(phases) {
			t.Fatalf("%s states: %+v", key, states)
		}
		for i, st := range states {
			if st.Phase != phases[i] || st.Means == "" {
				t.Errorf("%s state %d: %+v", key, i, st)
			}
		}
	}
	tr := transport()
	ran := map[string]string{}
	for _, o := range tr.Outcomes {
		ran[o.Status] = o.Ran
		if o.Answer == "" || o.Means == "" {
			t.Errorf("outcome %+v", o)
		}
	}
	if !reflect.DeepEqual(ran, map[string]string{OutcomeAnswered: "yes", OutcomeRefused: "no", OutcomeFailed: "no or partly", OutcomeClosed: "unknown", OutcomeTimedOut: "unknown"}) {
		t.Errorf("outcomes: %+v", tr.Outcomes)
	}
	if notes := strings.Join(tr.Notes, " | "); strings.Contains(notes, "ends at the") || !strings.Contains(notes, `"the relay closed: invalid frame"`) {
		t.Errorf("an oversized answer closes the relay at once, the notes say: %s", notes)
	}

	// 4. Expiry and retention, as the inbox keeps a task: listed as pending, closed once answered, and timed out after
	// InboxKeep; a read then drops it from memory only, and it leaves the disk at the next write.
	agent := all["agent task"]
	if agent.States[0].Status != "pending" || agent.States[1].Status != "completed" || agent.States[2].Status != "" {
		t.Fatalf("agent task statuses: %+v", agent.States)
	}
	var disk Kept
	for _, k := range agent.Kept {
		if k.Where == OnTargetDisk {
			disk = k
		}
	}
	if disk.ExpiresSeconds != int(access.InboxKeep/time.Second) || !strings.Contains(disk.Retained, "next written") || !strings.Contains(disk.Retained, "from memory only") {
		t.Fatalf("agent task kept: %+v", disk)
	}
	path := filepath.Join(t.TempDir(), "inbox.json")
	old := access.InboxEntry{ReceivedAt: time.Now().Add(-access.InboxKeep - time.Minute), Status: "pending"}
	old.Task.ID, old.Task.To = "tsk_old", "agt_1"
	raw, _ := json.Marshal([]access.InboxEntry{old})
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	box, err := access.OpenInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(box.List("")) != 0 {
		t.Fatal("a task past its expiry is still listed")
	}
	if onDisk, _ := os.ReadFile(path); !strings.Contains(string(onDisk), "tsk_old") {
		t.Fatal("reading the inbox deleted the expired task from disk: retention would equal expiry")
	}
	fresh := access.Task{ID: "tsk_new", To: "agt_1", From: "agt_2", OnBehalfOf: "usr_1", Thread: "thr_1"}
	fresh.Message.Parts = append(fresh.Message.Parts, struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{"text", "hi"})
	if err := box.Add(fresh); err != nil {
		t.Fatal(err)
	}
	if listed := box.List("agt_1"); len(listed) != 1 || listed[0].Status != agent.States[0].Status {
		t.Fatalf("a new task: %+v", listed)
	}
	if onDisk, _ := os.ReadFile(path); strings.Contains(string(onDisk), "tsk_old") {
		t.Fatal("the next write kept the expired task on disk")
	}
	if entry, err := box.Reply("tsk_new", "done"); err != nil || entry.Status != agent.States[1].Status {
		t.Fatalf("answered: %+v %v", entry, err)
	}
	if _, err := box.Reply("tsk_new", "again"); err == nil {
		t.Fatal("a closed task took a second reply")
	}
	for key, d := range all {
		for _, k := range d.Kept {
			if k.ExpiresSeconds != 0 && strings.HasPrefix(k.Expires, "never") {
				t.Errorf("%s: %+v", key, k)
			}
		}
	}
}
