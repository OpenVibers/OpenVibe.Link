//go:build !windows

package agent

import (
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/worker"
)

// TestPanelStopRefusesAJobItDidNotStop: the window's stop for job:<id> says "stopped" only for a job this computer's
// worker holds and stopped now. A malformed id, an id the worker never held, a job that already ended and a Link with
// no worker are refused (the panel answers 409 with the reason), and none of them writes "Stopped a job".
func TestPanelStopRefusesAJobItDidNotStop(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	sent := make(chan protocol.Message, 8)
	w := worker.New(config.WorkerConfig{Enabled: true, Functions: []config.FunctionConfig{{Name: "thumbnail",
		Version: "1.2.0", Command: []string{"/bin/false"}}}}, func(m protocol.Message) { sent <- m }, discard)
	t.Cleanup(w.Close)
	n := &Agent{log: discard, jobs: newJobs([]string{protocol.ClassFunction}), worker: w}
	held := testJob(jobID(1))
	if fault, reason := w.Admit(held); fault != "" {
		t.Fatalf("admit: %s %s", fault, reason)
	}
	activity := func() []string {
		n.mu.Lock()
		defer n.mu.Unlock()
		var out []string
		for _, a := range n.activity {
			out = append(out, a.Text)
		}
		return out
	}

	for _, id := range []string{"job:", "job:nope", "job:" + strings.ToLower(held.ID), "job:" + held.ID + " ",
		"job:" + jobID(2)} {
		if err := n.panelStop(id); err == nil {
			t.Fatalf("stop %q reported success", id)
		}
	}
	if got := activity(); len(got) != 0 {
		t.Fatalf("refused stops were recorded: %q", got)
	}
	if jobs := w.Jobs(); len(jobs) != 1 || jobs[0].State != "admitted" {
		t.Fatalf("a refused stop touched the held job: %+v", jobs)
	}

	// The held job is stopped once; a second click while it stops is no error and no second line.
	for range 2 {
		if err := n.panelStop("job:" + held.ID); err != nil {
			t.Fatalf("stop the held job: %v", err)
		}
	}
	if got := activity(); len(got) != 1 || got[0] != "Stopped a job" {
		t.Fatalf("activity = %q, want one \"Stopped a job\"", got)
	}
	if jobs := w.Jobs(); len(jobs) != 1 || jobs[0].State != "stopping" {
		t.Fatalf("jobs after stop = %+v", jobs)
	}

	// Once it ended (cancelled before it ran) the worker still keeps its job_exit, but a stop now is refused.
	w.Launch(held.ID)
	select {
	case m := <-sent:
		if ex, ok := m.(protocol.JobExit); !ok || ex.ID != held.ID || ex.Reason != protocol.ExitCancelled {
			t.Fatalf("sent %+v, want the job's cancelled job_exit", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no job_exit for the stopped job")
	}
	if err := n.panelStop("job:" + held.ID); err == nil || !strings.Contains(err.Error(), "already ended") {
		t.Fatalf("stop an ended job: %v", err)
	}
	if got := activity(); len(got) != 1 {
		t.Fatalf("an ended job's stop was recorded: %q", got)
	}
	select {
	case m := <-sent:
		t.Fatalf("a refused stop sent %+v", m)
	default:
	}

	// A Link with no worker runs no job: its stop is refused, never reported as done.
	if err := (&Agent{log: discard, jobs: newJobs(nil)}).panelStop("job:" + jobID(3)); err == nil {
		t.Fatal("stop with no worker reported success")
	}
}

// endedButNotDelivered is a worker holding one job that already ended, its job_exit caught by the stub and so never
// handed to the agent: the moment between the worker recording the end and Codes' list or the relay hearing of it.
func endedButNotDelivered(t *testing.T) (*worker.Worker, protocol.Job) {
	t.Helper()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	sent := make(chan protocol.Message, 8)
	w := worker.New(config.WorkerConfig{Enabled: true, Functions: []config.FunctionConfig{{Name: "thumbnail",
		Version: "1.2.0", Command: []string{"/bin/false"}}}}, func(m protocol.Message) { sent <- m }, discard)
	t.Cleanup(w.Close)
	j := testJob(jobID(7))
	if fault, reason := w.Admit(j); fault != "" {
		t.Fatalf("admit: %s %s", fault, reason)
	}
	w.Launch(j.ID)
	for {
		select {
		case m := <-sent:
			if ex, ok := m.(protocol.JobExit); ok && ex.ID == j.ID {
				return w, j
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the job never ended")
		}
	}
}

// TestPanelStopJobTwiceAtOnce: many clicks at once on one job stop it once and write one line.
func TestPanelStopJobTwiceAtOnce(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := worker.New(config.WorkerConfig{Enabled: true, Functions: []config.FunctionConfig{{Name: "thumbnail",
		Version: "1.2.0", Command: []string{"/bin/false"}}}}, func(protocol.Message) {}, discard)
	t.Cleanup(w.Close)
	n := &Agent{log: discard, jobs: newJobs([]string{protocol.ClassFunction}), worker: w}
	j := testJob(jobID(8))
	if fault, _ := w.Admit(j); fault != "" {
		t.Fatal(fault)
	}
	errs := make(chan error, 16)
	for range 16 {
		go func() { errs <- n.panelStop("job:" + j.ID) }()
	}
	for range 16 {
		if err := <-errs; err != nil {
			t.Fatalf("a click at once was refused: %v", err)
		}
	}
	n.mu.Lock()
	lines := len(n.activity)
	n.mu.Unlock()
	if lines != 1 {
		t.Fatalf("%d activity lines, want 1", lines)
	}
}

// TestPanelStopCodesTaskRefusesAnEndedRun: the Codes row still says running in the moment after its Run job ended;
// a stop then stopped nothing and must not be reported as done.
func TestPanelStopCodesTaskRefusesAnEndedRun(t *testing.T) {
	w, j := endedButNotDelivered(t)
	s := loadCodesTasks(t.TempDir(), "/home/alex", nil)
	args, _ := json.Marshal(map[string]any{"task_id": "tsk_01M6Q1Z8V4T7R2N5K3B9C6D0EF", "prompt": "x"})
	s.accepted(protocol.Job{ID: j.ID, Artifact: &protocol.Artifact{Name: codesArtifact}, Args: args})
	s.started(j.ID, time.Now().UnixMilli())
	n := &Agent{codes: s, worker: w}
	if err := n.panelStopCodesTask("tsk_01M6Q1Z8V4T7R2N5K3B9C6D0EF"); err == nil || !strings.Contains(err.Error(), "already ended") {
		t.Fatalf("a Run job that already ended: %v", err)
	}

	// A Run job still held and not ended is stopped, and its job_exit will say cancelled.
	live := testJob(jobID(9))
	if fault, _ := w.Admit(live); fault != "" {
		t.Fatal(fault)
	}
	s.accepted(protocol.Job{ID: live.ID, Artifact: &protocol.Artifact{Name: codesArtifact}, Args: json.RawMessage(`{"prompt":"y"}`)})
	if err := n.panelStopCodesTask(live.ID); err != nil {
		t.Fatalf("stop a waiting Run job: %v", err)
	}
	if jobs := w.Jobs(); len(jobs) != 1 || jobs[0].ID != live.ID || jobs[0].State != "stopping" {
		t.Fatalf("jobs after the stop = %+v", jobs)
	}
}

// TestRelayCancelRefusesAnEndedJob: another machine's cancel of its job in the moment after the job ended stopped
// nothing; the answer must not say cancelled.
func TestRelayCancelRefusesAnEndedJob(t *testing.T) {
	w, j := endedButNotDelivered(t)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := &Agent{log: discard, jobs: newJobs([]string{protocol.ClassFunction}), worker: w,
		remoteJobs: map[string]string{j.ID: "lnk_sender"}, relaySources: map[string]relaySource{}}
	data, _ := json.Marshal(map[string]string{"id": j.ID})
	_, out, err := n.dispatchRelay(&machineRelay{Peer: "lnk_sender"}, "worker",
		relayRequest{ID: "mrl_1", Action: "cancel", Data: data})
	if err == nil || !strings.Contains(err.Error(), "already ended") {
		t.Fatalf("an ended job's cancel answered %v, %v", out, err)
	}

	// The machine's job still held and not ended is cancelled, and the answer says so.
	live := testJob(jobID(10))
	if fault, _ := w.Admit(live); fault != "" {
		t.Fatal(fault)
	}
	n.remoteJobs[live.ID] = "lnk_sender"
	data, _ = json.Marshal(map[string]string{"id": live.ID})
	_, out, err = n.dispatchRelay(&machineRelay{Peer: "lnk_sender"}, "worker",
		relayRequest{ID: "mrl_2", Action: "cancel", Data: data})
	if got, _ := out.(map[string]any); err != nil || got["cancelled"] != true {
		t.Fatalf("cancel a held job answered %v, %v", out, err)
	}
	if jobs := w.Jobs(); len(jobs) != 1 || jobs[0].ID != live.ID || jobs[0].State != "stopping" {
		t.Fatalf("jobs after the cancel = %+v", jobs)
	}
}

// TestReceiptStopRefusesAnEndedJob: an accepted receipt's Stop drawn while its job ran, pressed in the moment after the
// job ended, stopped nothing; like Running's Stop it is refused and writes no "Stopped a job".
func TestReceiptStopRefusesAnEndedJob(t *testing.T) {
	w, j := endedButNotDelivered(t)
	n := receiptAgent()
	n.worker = w
	n.addReceipt("receipt E", j, true)
	n.mu.Lock()
	num := n.activity[0].receipt
	n.mu.Unlock()
	if num == 0 {
		t.Fatal("the accepted receipt got no acceptance number")
	}
	if err := n.panelStop(receiptStopID(num)); err == nil || !strings.Contains(err.Error(), "already ended") {
		t.Fatalf("a receipt's Stop of an ended job: %v", err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, a := range n.activity {
		if a.Text == "Stopped a job" {
			t.Fatalf("an ended job's receipt Stop was recorded: %+v", n.activity)
		}
	}
}
