package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/mcp"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
)

// commandScope is whether dispatchRelay runs a scope's operations as computer commands (through the answer cache).
func commandScope(scope string) bool { return scope != "agent" && scope != "send" && scope != "worker" }

// machine_use_details names a target's switch exactly where dispatchRelay checks one, and that switch's own name; and
// every bound it gives on what is kept is the one this package keeps to.
func TestDetailsNameTheSwitchAndTheKeepingTheTargetDoes(t *testing.T) {
	for _, scope := range []string{"agent", "send", "screen", "desk", "computer", "worker"} {
		for _, action := range access.Actions(scope) {
			if !validRelayAction(scope, action) {
				t.Fatalf("%s %s: the relay refuses a listed action", scope, action)
			}
			d, err := mcp.Describe(scope, action)
			if err != nil {
				t.Fatalf("%s %s: %v", scope, action, err)
			}
			op := d.Actions[0]
			if want := capabilityForKind[relayCapability(scope, action)]; op.Switch != want {
				t.Fatalf("%s %s: the target checks the %q switch, the details say %q", scope, action, want, op.Switch)
			}
			cached := false
			for _, k := range op.Kept {
				if strings.Contains(k.What, "activity line") && k.Max != activityKept {
					t.Fatalf("%s %s: activity kept %d, the Link keeps %d", scope, action, k.Max, activityKept)
				}
				if strings.Contains(k.What, "answer, with its data") {
					cached = true
					if k.Where != mcp.OnTargetMemory || k.Max != commandAnswersKept || k.ExpiresSeconds != int(commandAnswerTTL/time.Second) {
						t.Fatalf("%s %s: answer cache %+v, the Link keeps %d for %s", scope, action, k, commandAnswersKept, commandAnswerTTL)
					}
					// A forgotten answer leaves its id, and a repeat of that id is refused as unknown, never run again.
					forgotten := fmt.Sprint(commandAnswersKept * safety.ForgottenPerAnswer)
					if strings.Contains(k.Expires, "runs again") || !strings.Contains(k.Expires, "not run again") || !strings.Contains(k.Retained, "newest "+forgotten+" forgotten ids") {
						t.Fatalf("%s %s: answer cache %+v, the Link answers a forgotten id as unknown and keeps the newest %s", scope, action, k, forgotten)
					}
				}
			}
			if cached != commandScope(scope) {
				t.Fatalf("%s %s: details say the answer is cached: %v; dispatchRelay runs it as a command: %v", scope, action, cached, commandScope(scope))
			}
		}
	}
}

// A relayed worker job's job_exit (its result included) stays on the target after the job ended, as the details say,
// and status reaches the job only while it runs, as they say too.
func TestRelayedJobExitIsKeptAndStatusEndsWithTheJob(t *testing.T) {
	n := &Agent{opt: Options{Creds: &credentials.Credentials{Principal: "lnk_target"}}, jobs: newJobs([]string{protocol.ClassFunction}),
		remoteJobs: map[string]string{}, relaySources: map[string]relaySource{}}
	job := protocol.Job{ID: "job_01JAB2C3D4E5F6G7H8J9K00960", Class: protocol.ClassFunction, Artifact: &protocol.Artifact{Name: "thumbnail", Version: "1.2.0"},
		Args: json.RawMessage(`{}`), TTLMS: 60000, Limits: protocol.JobLimits{WallMS: 1000, CPUMS: 1000, MemBytes: 1 << 20}}
	if err := n.jobRelayed(protocol.JobRequest{Job: job, Relayed: true}, relaySource{to: "lnk_caller", scope: "worker", relay: "rly_one", bodyID: "mrl_one"}); err != nil {
		t.Fatal(err)
	}
	session := &machineRelay{ID: "rly_one", Peer: "lnk_caller", Claims: access.Claims{ID: "gra_12345678"}}
	status := relayRequest{ID: "mrl_two", Action: "status", Data: json.RawMessage(`{"id":"` + job.ID + `"}`)}
	if _, data, err := n.dispatchRelay(session, "worker", status); err != nil || data == nil {
		t.Fatalf("status while the job runs: %v %v", data, err)
	}
	code := 0
	n.sendJobFrame(protocol.JobExit{ID: job.ID, Reason: "exited", Code: &code, Result: json.RawMessage(`{"answer":42}`)})
	kept, ok := n.jobs.answer(job.ID)
	if exit, isExit := kept.(protocol.JobExit); !ok || !isExit || string(exit.Result) != `{"answer":42}` {
		t.Fatalf("the ended job's answer on the target: %+v", kept)
	}
	if _, _, err := n.dispatchRelay(session, "worker", status); err == nil {
		t.Fatal("status reached a job that ended")
	}

	run, err := mcp.Describe("worker", "run")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, k := range run.Actions[0].Kept {
		if strings.Contains(k.What, "job_exit") && k.Where == mcp.OnTargetMemory && k.Max == jobSeenMax {
			found = true
		}
	}
	if !found {
		t.Fatalf("worker run's details do not say the target keeps its job_exit: %+v", run.Actions[0].Kept)
	}
	st, err := mcp.Describe("worker", "status")
	if err != nil || !strings.Contains(strings.Join(st.Actions[0].Policy, " "), "only while it runs") {
		t.Fatalf("worker status's details: %+v %v", st, err)
	}
}

// The ways machine_use ends are told as the caller sees them: an answer the target allows (data within
// max_answer_data_bytes) can be over max_answer_frame_bytes once framed, and then the call ends at once as closed
// ("the relay closed: invalid frame"), not at the timeout; and a timed-out call reads as the details say.
func TestDetailsOutcomesAreWhatTheCallerSees(t *testing.T) {
	d, err := mcp.Describe("computer", "browser")
	if err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]mcp.Outcome{}
	for _, o := range d.Transport.Outcomes {
		outcomes[o.Status] = o
	}
	if outcomes[mcp.OutcomeTimedOut].Answer != relayTimeoutError || outcomes[mcp.OutcomeTimedOut].Ran != "unknown" {
		t.Fatalf("timed out: %+v, machine_use answers %q", outcomes[mcp.OutcomeTimedOut], relayTimeoutError)
	}
	closedPrefix, _, _ := strings.Cut(outcomes[mcp.OutcomeClosed].Answer, "<")
	if closedPrefix != "the relay closed: " || outcomes[mcp.OutcomeClosed].Ran != "unknown" {
		t.Fatalf("closed: %+v", outcomes[mcp.OutcomeClosed])
	}

	// A page's text with < and > in it: within what the target allows, over what this machine takes once framed.
	// The plugin writes it with Python's json, which leaves < and > as they are.
	text := json.RawMessage(`"` + strings.Repeat("<b>", (protocol.MaxAckData-2)/3) + `"`)
	if len(text) > d.Transport.MaxAnswerDataBytes {
		t.Fatalf("the data is %d bytes, over the target's %d", len(text), d.Transport.MaxAnswerDataBytes)
	}
	body, err := relayAnswerBody("mrl_one", protocol.AckData{ID: "mrl_one", LatencyMS: 12, Data: text})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) <= d.Transport.MaxAnswerFrameBytes {
		t.Fatalf("the frame is %d bytes, within %d", len(body), d.Transport.MaxAnswerFrameBytes)
	}
	wait := make(chan relayReply, 1)
	session := &machineRelay{ID: "rly_one", Peer: "lnk_target", Scopes: map[string]bool{"computer": true}, Opener: true, WaitingID: "mrl_one",
		Expires: time.Now().Add(time.Hour), CheckedAt: time.Now()}
	n := &Agent{relaySessions: map[string]*machineRelay{session.ID: session}, relayWaiting: map[string]chan relayReply{"mrl_one": wait}}
	n.receiveRelayFrame(protocol.RelayFrame{Relay: session.ID, From: "lnk_target", Scope: "computer", Body: body})
	select {
	case reply := <-wait:
		if reply.OK || reply.Error != "the relay closed: invalid frame" || !strings.HasPrefix(reply.Error, closedPrefix) {
			t.Fatalf("an oversized answer: %+v", reply)
		}
	default:
		t.Fatal("an oversized answer left the call waiting for the timeout")
	}
	if !strings.Contains(strings.Join(d.Transport.Notes, " "), `"the relay closed: invalid frame"`) {
		t.Fatalf("the notes do not say how an oversized answer ends: %v", d.Transport.Notes)
	}
}
