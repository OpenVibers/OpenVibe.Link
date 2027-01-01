package worker

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// ledgerWorker is a Worker keeping its job records in dir, whose jobs never run (no sandbox in these tests).
func ledgerWorker(t *testing.T, dir string, s *sink) *Worker {
	t.Helper()
	cfg := helperConfig(t, config.WorkerCaps{MaxJobs: 4}, "sleep")
	cfg.JobsDir = dir
	w := New(cfg, s.send, quiet())
	w.isolate = func(*exec.Cmd, config.WorkerConfig, plan) (*sandbox, error) {
		return nil, errors.New("not in this test")
	}
	return w
}

func knownExit(t *testing.T, w *Worker, id string) protocol.JobExit {
	t.Helper()
	m, ok := w.Known(id)
	if !ok {
		t.Fatalf("%s unknown after the restart", id)
	}
	ex, ok := m.(protocol.JobExit)
	if !ok {
		t.Fatalf("%s answered %T after the restart, want its job_exit", id, m)
	}
	return ex
}

// TestRestartReportsHeldJobsStopped: the Link dies (no Close) while it holds a job from Bot, admitted or started. The
// next run reports each one stopped, with no code, a null result and no usage beyond what was already sent: never as
// exited and never as a result. A resent job frame gets that job_exit and the job never runs again; the report is
// resent after a reconnect until Bot acks it, and survives a second restart until then. A relayed job is not kept.
func TestRestartReportsHeldJobsStopped(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "worker-jobs")
	s1 := &sink{}
	w1 := ledgerWorker(t, dir, s1)
	held, started, relayed := testJob(1, "sleep"), testJob(2, "sleep"), testJob(3, "sleep")
	for _, j := range []protocol.Job{held, started} {
		if f, r := w1.Admit(j); f != "" {
			t.Fatalf("%s %s", f, r)
		}
	}
	if f, r := w1.AdmitFrom(relayed, OriginRelayed); f != "" {
		t.Fatalf("%s %s", f, r)
	}
	// As execute does once the job runs confined and job_started goes out.
	w1.mu.Lock()
	jb := w1.jobs[started.ID]
	jb.started, jb.startedMS = true, 1_766_000_000_000
	w1.recordLocked(jb)
	w1.mu.Unlock()
	// Windows reports a fixed 0666 for an ordinary file; the 0600 promise is a Unix mode.
	if fi, err := os.Stat(filepath.Join(dir, held.ID+".json")); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("held job's record: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(dir, relayed.ID+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a relayed job was recorded: %v", err)
	}

	// The Link is killed here: w1 is never closed. A new run reads what it left.
	s2 := &sink{}
	w2 := ledgerWorker(t, dir, s2)
	for _, id := range []string{held.ID, started.ID} {
		ex := knownExit(t, w2, id)
		if ex.Reason != protocol.ExitStopped || ex.Code != nil || string(ex.Result) != "null" || ex.Usage.WallMS != 0 || ex.Detail != "" {
			t.Fatalf("%s reported %+v, want stopped with no code, result or usage", id, ex)
		}
	}
	if ex := knownExit(t, w2, held.ID); ex.Usage.StartedMS != nil {
		t.Fatalf("a job that never started has started_ms %d", *ex.Usage.StartedMS)
	}
	if ex := knownExit(t, w2, started.ID); ex.Usage.StartedMS == nil || *ex.Usage.StartedMS != 1_766_000_000_000 {
		t.Fatalf("started job's started_ms: %+v", ex.Usage)
	}
	if _, ok := w2.Known(relayed.ID); ok {
		t.Fatal("a relayed job is known after the restart")
	}
	if jobs := w2.Jobs(); len(jobs) != 0 {
		t.Fatalf("jobs from before the restart listed as running: %+v", jobs)
	}

	// Bot resends the job frame: no second reservation, no second run.
	if f, r := w2.Admit(held); f != "" {
		t.Fatalf("resent job refused: %s %s", f, r)
	}
	w2.Launch(held.ID)
	time.Sleep(100 * time.Millisecond)
	if n := s2.count(protocol.TypeJobStarted, held.ID) + s2.count(protocol.TypeJobExit, held.ID); n != 0 {
		t.Fatalf("a job held before the restart ran again: %d frames", n)
	}

	// After the reconnect: every report goes out, and again on a job_cancel, until job_exit_ack.
	w2.Resend()
	if s2.count(protocol.TypeJobExit, held.ID) != 1 || s2.count(protocol.TypeJobExit, started.ID) != 1 {
		t.Fatalf("job_exits after the reconnect: %+v", s2.all())
	}
	if !w2.Cancel(held.ID) || s2.count(protocol.TypeJobExit, held.ID) != 2 {
		t.Fatal("job_cancel did not resend the job_exit")
	}
	w2.ExitAck(held.ID)
	if _, err := os.Stat(filepath.Join(dir, held.ID+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("acked job's record kept: %v", err)
	}

	// A second restart: only the unacked report is left, the same as before.
	w3 := ledgerWorker(t, dir, &sink{})
	if _, ok := w3.Known(held.ID); ok {
		t.Fatal("an acked job is reported again after a second restart")
	}
	if ex := knownExit(t, w3, started.ID); ex.Reason != protocol.ExitStopped || ex.Usage.StartedMS == nil {
		t.Fatalf("second restart: %+v", ex)
	}
}

// TestRestartResendsEndedJobExit: a job that ended before the restart, with its job_exit not acked yet, is reported
// again exactly as it ended (its exit code and result too); one a graceful shutdown stopped is reported stopped.
func TestRestartResendsEndedJobExit(t *testing.T) {
	dir := t.TempDir()
	w1 := ledgerWorker(t, dir, &sink{})
	done, stopped := testJob(1, "sleep"), testJob(2, "sleep")
	for _, j := range []protocol.Job{done, stopped} {
		if f, r := w1.Admit(j); f != "" {
			t.Fatalf("%s %s", f, r)
		}
	}
	zero, startedMS := 0, int64(1_766_000_000_000)
	cpu, mem := int64(900), int64(1<<20)
	ended := protocol.JobExit{ID: done.ID, Reason: protocol.ExitExited, Code: &zero, Result: json.RawMessage(`{"ok":true,"summary":"README fixed"}`),
		Usage: protocol.JobExitUsage{StartedMS: &startedMS, WallMS: 2400, CPUMS: &cpu, MemPeakBytes: &mem}}
	w1.mu.Lock()
	w1.endLocked(w1.jobs[done.ID], ended) // as run does when the job ends
	w1.mu.Unlock()
	w1.Close()

	w2 := ledgerWorker(t, dir, &sink{})
	got := knownExit(t, w2, done.ID)
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(ended)
	if string(a) != string(b) {
		t.Fatalf("after the restart %s, want %s", a, b)
	}
	if ex := knownExit(t, w2, stopped.ID); ex.Reason != protocol.ExitStopped || string(ex.Result) != "null" {
		t.Fatalf("stopped by the shutdown: %+v", ex)
	}
}

// TestLedgerHousekeeping: a record past ledgerKeep and a write a crash cut short are removed at the restart; a record
// that cannot be read, or names another job, still says its job was held, so that job is reported stopped; a file that
// is not a job record is left alone. Without a jobs directory nothing is kept.
func TestLedgerHousekeeping(t *testing.T) {
	dir := t.TempDir()
	old, other := testJob(1, "sleep"), testJob(2, "sleep")
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	stale := write(old.ID+".json", `{"id":"`+old.ID+`"}`)
	past := time.Now().Add(-ledgerKeep - time.Hour)
	if err := os.Chtimes(stale, past, past); err != nil {
		t.Fatal(err)
	}
	wrong := write(other.ID+".json", `{"id":"`+old.ID+`"}`)
	cut := testJob(3, "sleep")
	write(cut.ID+".json", `{"id":"`+cut.ID+`","exit":{"id":`)
	tmp := write(".job-123", `{"id":`)
	keep := write("notes.txt", "mine")
	w := ledgerWorker(t, dir, &sink{})
	if _, ok := w.Known(old.ID); ok {
		t.Fatal("a record past ledgerKeep reported")
	}
	for _, id := range []string{other.ID, cut.ID} {
		if ex := knownExit(t, w, id); ex.Reason != protocol.ExitStopped || string(ex.Result) != "null" || ex.Code != nil {
			t.Fatalf("unreadable record of %s reported %+v, want stopped", id, ex)
		}
	}
	var rec ledgerRecord
	if raw, err := os.ReadFile(wrong); err != nil || json.Unmarshal(raw, &rec) != nil || rec.Exit == nil || rec.Exit.ID != other.ID {
		t.Fatalf("the unreadable record was not rewritten as its stopped report: %+v %v", rec, err)
	}
	for _, p := range []string{stale, tmp} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s kept: %v", filepath.Base(p), err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("a file that is not a record was removed: %v", err)
	}

	cfg := helperConfig(t, config.WorkerCaps{}, "sleep")
	none := New(cfg, (&sink{}).send, quiet())
	if f, r := none.Admit(testJob(4, "sleep")); f != "" {
		t.Fatalf("%s %s", f, r)
	}
	if none.ledgerPath(testJob(4, "sleep").ID) != "" {
		t.Fatal("a worker without a jobs directory keeps records")
	}
}
