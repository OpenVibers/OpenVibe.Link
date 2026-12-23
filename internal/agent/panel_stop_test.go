//go:build !windows

package agent

import (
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
