package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/link"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

func TestAgentTaskQueueRequiresOwnerSwitch(t *testing.T) {
	inbox, err := access.OpenInbox(filepath.Join(t.TempDir(), "inbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	n := &Agent{opt: Options{Config: cfg, Creds: &credentials.Credentials{Principal: "lnk_target", Network: "https://openvibe.network"}}, accessInbox: inbox, localAgents: map[string]localAgent{"codex": {ID: "agt_target", Owner: "usr_owner"}}}
	task := access.Task{ID: "tsk_12345678", To: "agt_target", From: "agt_sender", OnBehalfOf: "usr_owner", Thread: "thr_12345678"}
	task.Message.Parts = append(task.Message.Parts, struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{Type: "text", Text: "hello"})
	raw, _ := json.Marshal(task)
	frame := protocol.AgentTaskFrame{Task: raw}
	if err := n.receiveAgentTask(frame); err == nil {
		t.Fatal("off switch accepted task")
	}
	cfg.AgentsTalk = true
	if err := n.receiveAgentTask(frame); err != nil {
		t.Fatal(err)
	}
	if len(inbox.List("agt_target")) != 1 {
		t.Fatal("task did not enter inbox")
	}
	frame.Task = json.RawMessage(`{"id":"tsk_12345678","to":"agt_elsewhere","from":"agt_sender","on_behalf_of":"usr_owner","thread":"thr_12345678","message":{"parts":[{"type":"text","text":"hello"}]}}`)
	if err := n.receiveAgentTask(frame); err == nil {
		t.Fatal("task for an unregistered agent accepted")
	}
}

func TestMachineAccessAnswersKeepGrantTokenPrivate(t *testing.T) {
	raw := json.RawMessage(`{"grant":{"id":"gra_12345678","grant_token":"fake-private-value"},"requests":[{"credential":"fake-private-value","status":"pending"}]}`)
	public := string(publicData(raw))
	if strings.Contains(public, "fake-private-value") || !strings.Contains(public, "gra_12345678") {
		t.Fatalf("unsafe access answer: %s", public)
	}
}

func TestMachineRelayIDIsSeparateFromBotCommandIDs(t *testing.T) {
	if !validOperationID(access.NewRelayID()) || !validRelayID("rly_01J8Z4M2Q0R7T9YV3K6N8P1W2Z") ||
		validOperationID("cmd_12345678") || validRelayID("mrl_12345678901234567890123456789012") ||
		validRelayID("rly_cmd.12345678") || validOperationID("mrl_zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz") {
		t.Fatal("relay id namespace accepted a command or malformed id")
	}
}

func TestLocalAgentRegistrationIDsSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	items := map[string]localAgent{"codex": {ID: "agt_12345678", Owner: "usr_12345678"}}
	if err := saveLocalAgents(dir, items); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "agent-directory.json"))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatalf("directory file permissions: %v %v", info, err)
	}
	if got := loadLocalAgents(dir)["codex"]; got != items["codex"] {
		t.Fatalf("registration id changed: %+v", got)
	}
}

func TestIncomingAccessRequestReadsBothContractAndFirstNetworkTimes(t *testing.T) {
	first := incomingAccessRequest{FromMachineName: "laptop", Scopes: []string{"screen", "desk"}, DurationSeconds: 3600}
	if err := json.Unmarshal([]byte(`{"asked_at":"2026-11-11T20:00:00Z","pending_until":"2026-11-12T20:00:00Z"}`), &first); err != nil {
		t.Fatal(err)
	}
	if first.askedAt() != "2026-11-11T20:00:00Z" || first.expiresAt() != "2026-11-12T20:00:00Z" {
		t.Fatalf("first Network fields: %+v", first)
	}
	contract := incomingAccessRequest{FromMachineName: "laptop", Scopes: []string{"screen", "desk"}, DurationSeconds: 3600}
	if err := json.Unmarshal([]byte(`{"requested_at":"2026-11-11T20:00:00Z","expires_at":"2026-11-12T20:00:00Z"}`), &contract); err != nil {
		t.Fatal(err)
	}
	if contract.askedAt() != "2026-11-11T20:00:00Z" || contract.expiresAt() != "2026-11-12T20:00:00Z" {
		t.Fatalf("contract fields: %+v", contract)
	}
	title, body := accessRequestWords(contract)
	if title != "laptop asks for access" || body != "Watch the screen and use a private desk, for 1 hour." {
		t.Fatalf("tray words: %q / %q", title, body)
	}
}

func TestEveryRelayScopeMapsToItsLocalFeature(t *testing.T) {
	valid := map[string][]string{
		"agent":    {"task"},
		"send":     {"offer"},
		"screen":   {protocol.KindScreen, protocol.KindScreenStream},
		"desk":     {protocol.KindDesk, protocol.KindDeskStream},
		"computer": {protocol.KindExec, protocol.KindFS, protocol.KindInput, protocol.KindBrowser, protocol.KindProbe},
		"worker":   {"run", "status", "cancel"},
	}
	for scope, actions := range valid {
		for _, action := range actions {
			if !validRelayAction(scope, action) {
				t.Errorf("%s/%s refused", scope, action)
			}
		}
	}
	for _, bad := range [][2]string{{"agent", "run"}, {"send", "task"}, {"screen", "exec"}, {"worker", "browse"}, {"admin", "run"}} {
		if validRelayAction(bad[0], bad[1]) {
			t.Errorf("%s/%s accepted", bad[0], bad[1])
		}
	}
	if relayCapability("screen", protocol.KindScreen) != protocol.KindScreen ||
		relayCapability("desk", protocol.KindDesk) != protocol.KindDesk ||
		relayCapability("computer", protocol.KindExec) != protocol.KindExec ||
		relayCapability("worker", "run") != "" {
		t.Fatal("capability mapping")
	}
}

// countingTokens stands in for the Network sign-in: every Token call is a contact with Network.
type countingTokens struct{ calls int }

func (c *countingTokens) Token(context.Context) (credentials.Secret, error) {
	c.calls++
	return credentials.Secret{}, errors.New("no Network in this test")
}
func (c *countingTokens) Invalidate() {}

func TestWorkerCancelAndStatusTakeOnlyAnID(t *testing.T) {
	const id = "job_01JAB2C3D4E5F6G7H8J9K00960"
	var logs bytes.Buffer
	n := &Agent{opt: Options{Config: config.Default(), Creds: &credentials.Credentials{Principal: "lnk_receiver", Network: "https://openvibe.network"}},
		log: slog.New(slog.NewTextHandler(&logs, nil)), jobs: newJobs([]string{protocol.ClassFunction}),
		remoteJobs: map[string]string{id: "lnk_sender"}, relaySources: map[string]relaySource{}}
	if _, accepted := n.jobs.request(protocol.JobRequest{Job: protocol.Job{ID: id, Class: protocol.ClassFunction,
		Artifact: &protocol.Artifact{Name: "thumbnail", Version: "1.2.0"}, Args: json.RawMessage(`{}`), TTLMS: 60000,
		Limits: protocol.JobLimits{WallMS: 30000, CPUMS: 30000, MemBytes: 268435456}}}); !accepted {
		t.Fatal("could not seed the job")
	}
	session := &machineRelay{ID: "rly_one", Peer: "lnk_sender"}
	bad := []string{
		`{"id":"` + id + `","force":true}`,
		`{"id":"` + id + `","signal":"KILL"}`,
		`{"id":"` + id + `","since":0}`,
		`{"ID":"` + id + `"}`,
		`{"Id":"` + id + `","id":"` + id + `x"}`,
		`{"id":7}`,
		`{}`,
		`null`,
		`["` + id + `"]`,
		`"` + id + `"`,
	}
	for _, action := range []string{"status", "cancel"} {
		for _, data := range bad {
			immediate, answer, err := n.dispatchRelay(session, "worker", relayRequest{ID: "mrl_one", Action: action, Data: json.RawMessage(data)})
			if !immediate || err == nil || answer != nil {
				t.Fatalf("%s with %s was not refused: %v %v", action, data, answer, err)
			}
		}
	}
	if strings.Contains(logs.String(), "job_cancel") {
		t.Fatalf("a refused cancel reached the job: %s", logs.String())
	}
	_, _, err := n.dispatchRelay(session, "worker", relayRequest{ID: "mrl_one", Action: "cancel", Data: json.RawMessage(`{"id":"` + id + `","force":true}`)})
	if err == nil || !strings.Contains(err.Error(), `only {"id"}`) {
		t.Fatalf("an extra field is not named as the reason: %v", err)
	}
	if _, answer, err := n.dispatchRelay(session, "worker", relayRequest{ID: "mrl_one", Action: "status", Data: json.RawMessage(`{"id":"` + id + `"}`)}); err != nil || answer == nil {
		t.Fatalf("a plain status was refused: %v", err)
	}
	// A plain cancel gets past the id check to the cancel itself. This Link has no worker, so nothing was stopped and
	// the answer says so instead of "cancelled" (TestRelayCancelRefusesAnEndedJob covers a worker that holds the job).
	if _, answer, err := n.dispatchRelay(session, "worker", relayRequest{ID: "mrl_one", Action: "cancel", Data: json.RawMessage(` { "id" : "` + id + `" } `)}); answer != nil || err == nil || err.Error() != "job not found" {
		t.Fatalf("a plain cancel with no worker answered %v, %v", answer, err)
	}

	// The asking side refuses the same data before it asks Network for a grant token.
	tokens := &countingTokens{}
	n.accessClient = &access.Client{Origin: "https://openvibe.network", Tokens: tokens}
	n.link = &link.Link{}
	for _, action := range []string{"status", "cancel"} {
		raw, _ := json.Marshal(map[string]any{"machine": "lnk_target", "scope": "worker", "action": action, "data": json.RawMessage(`{"id":"` + id + `","force":true}`)})
		if answer := n.machineUse(raw); !strings.Contains(answer.Error, `only {"id"}`) || tokens.calls != 0 {
			t.Fatalf("%s with an extra field was sent: %q, %d Network calls", action, answer.Error, tokens.calls)
		}
	}
	raw, _ := json.Marshal(map[string]any{"machine": "lnk_target", "scope": "worker", "action": "status", "data": json.RawMessage(`{"id":"` + id + `"}`)})
	if n.machineUse(raw); tokens.calls != 1 {
		t.Fatalf("a plain status did not go on to Network: %d calls", tokens.calls)
	}
}

// A computer action's level goes beside its data in the relay body, never inside it: the computer plugin refuses a
// field its kind does not read (plan item 13), so a "level":"observe" left in an fs read to an observe-level machine
// would be refused where it used to run. The target strips it too, for a Link that still sends it there.
func TestComputerRelayLevelLeavesTheActionData(t *testing.T) {
	for _, tc := range []struct{ in, level, data string }{
		{`{"op":"read","path":"/tmp/a","level":"observe"}`, "observe", `{"op":"read","path":"/tmp/a"}`},
		{`{"action":"click","x":1,"y":2,"level":"full"}`, "full", `{"action":"click","x":1,"y":2}`},
		{`{"op":"stat","path":"/tmp/a"}`, "ask", `{"op":"stat","path":"/tmp/a"}`},
		{`{"op":"stat","level":"root"}`, "ask", `{"op":"stat"}`},
		{`{"op":"stat","level":5}`, "ask", `{"op":"stat"}`},
		{`{"level":null}`, "ask", `{}`},
		{`{}`, "ask", `{}`},
		// Read and taken out in any letter case, as encoding/json matches it and the target strips it (withoutRelayLevel).
		{`{"op":"stat","Level":"observe"}`, "observe", `{"op":"stat"}`},
		{`{"op":"stat","LEVEL":"full","path":"/tmp/a"}`, "full", `{"op":"stat","path":"/tmp/a"}`},
	} {
		level, data, ok := computerRelayData(json.RawMessage(tc.in))
		if !ok || level != tc.level {
			t.Fatalf("%s: level %q ok %v, want %q", tc.in, level, ok, tc.level)
		}
		var got, want map[string]any
		if json.Unmarshal(data, &got) != nil || json.Unmarshal([]byte(tc.data), &want) != nil {
			t.Fatalf("%s: data %s", tc.in, data)
		}
		if _, left := got["level"]; left || len(got) != len(want) {
			t.Fatalf("%s: data %s, want %s", tc.in, data, tc.data)
		}
		for key, value := range want {
			if gotValue, present := got[key]; !present || gotValue != value {
				t.Fatalf("%s: data %s, want %s", tc.in, data, tc.data)
			}
		}
	}
	for _, bad := range []string{`[1]`, `null`, `"fs"`, `{`} {
		if _, _, ok := computerRelayData(json.RawMessage(bad)); ok {
			t.Fatalf("%s accepted as a computer action", bad)
		}
	}
}
