package worker

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// ledgerKeep is how long a job's record is kept when Bot never acks its job_exit (Bot answers a job it does not know
// with an error, never an ack), so such a record cannot stay on the machine for good.
const ledgerKeep = 7 * 24 * time.Hour

// ledgerRecord is what the worker keeps on disk of a job from Bot (worker.jobs_dir, one file per job id) from its
// admission until Bot acks its job_exit: the job is held (no exit yet) or ended (its job_exit, as sent). After a restart
// of the Link, an ended job's job_exit is resent as it was, and a held one is reported stopped (recoverLedger).
type ledgerRecord struct {
	ID        string            `json:"id"`
	StartedMS int64             `json:"started_ms,omitempty"` // set once job_started went out
	Exit      *protocol.JobExit `json:"exit,omitempty"`
}

// ledgerPath is the file of job id's record; "" when the worker keeps none or id is not a job id.
func (w *Worker) ledgerPath(id string) string {
	if w.cfg.JobsDir == "" || !protocol.ValidJobID(id) {
		return ""
	}
	return filepath.Join(w.cfg.JobsDir, id+".json")
}

// recordLocked writes jb's record as it is now. A relayed job has none: its answer goes to the machine that asked
// through a session that ends with this Link, and Bot never heard of it.
func (w *Worker) recordLocked(jb *job) {
	p := w.ledgerPath(jb.req.ID)
	if p == "" || jb.origin == OriginRelayed {
		return
	}
	rec := ledgerRecord{ID: jb.req.ID, Exit: jb.exit}
	if jb.started {
		rec.StartedMS = jb.startedMS
	}
	raw, err := json.Marshal(rec)
	if err == nil {
		err = writeFileAtomic(p, raw)
	}
	if err != nil {
		w.log.Error("job record not kept: a restart of the Link now would not report this job", "id", jb.req.ID, "err", err)
	}
}

// forgetLocked removes job id's record.
func (w *Worker) forgetLocked(id string) {
	if p := w.ledgerPath(id); p != "" {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			w.log.Warn("job record not removed", "id", id, "err", err)
		}
	}
}

// writeFileAtomic writes raw to path (0600) through a temporary file in the same directory, so a crash leaves the old
// record or the new one, never half of one.
func writeFileAtomic(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".job-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// recoverLedger takes up, at New, the records a previous run of the Link left. An ended job is held again with its
// job_exit exactly as it was, resent until Bot acks it. A job the Link still held when it stopped without ending it (a
// crash, a kill, power lost) ended with the Link: its process went with it (the sandbox kills a job whose Link dies),
// and so did any result. It is reported stopped with a null result and no exit code, never as exited or as a result,
// and its usage adds nothing to the seconds its job_usage frames already reported. Either way a resent job frame for
// that id gets that job_exit (Known), never a second run.
func (w *Worker) recoverLedger() {
	dir := w.cfg.JobsDir
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			w.log.Error("job records not read: jobs held before the restart are not reported", "dir", dir, "err", err)
		}
		return
	}
	var recs []ledgerRecord
	for _, e := range entries {
		name := e.Name()
		p := filepath.Join(dir, name)
		if strings.HasPrefix(name, ".job-") { // a write cut short
			_ = os.Remove(p)
			continue
		}
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !protocol.ValidJobID(id) || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if time.Since(info.ModTime()) > ledgerKeep {
			_ = os.Remove(p)
			continue
		}
		var rec ledgerRecord
		raw, err := os.ReadFile(p)
		if err == nil {
			err = json.Unmarshal(raw, &rec)
		}
		if err != nil || rec.ID != id || (rec.Exit != nil && rec.Exit.ID != id) {
			// Its name still says the Link held this job: it is reported stopped, never forgotten as if it were none.
			w.log.Error("job record unreadable: the job is reported stopped", "id", id, "err", err)
			rec = ledgerRecord{ID: id}
		}
		recs = append(recs, rec)
	}
	sort.Slice(recs, func(a, b int) bool { return recs[a].ID < recs[b].ID }) // job ids are ULIDs: oldest first
	if len(recs) > endedMax {
		for _, r := range recs[:len(recs)-endedMax] {
			w.forgetLocked(r.ID)
		}
		recs = recs[len(recs)-endedMax:]
	}
	held := 0
	for _, rec := range recs {
		jb := &job{req: protocol.Job{ID: rec.ID}, launched: true, started: rec.StartedMS > 0, startedMS: rec.StartedMS, exit: rec.Exit}
		if jb.exit == nil {
			ex := notRun(rec.ID, protocol.ExitStopped)
			if rec.StartedMS > 0 {
				started := rec.StartedMS
				ex.Usage.StartedMS = &started
			}
			jb.exit = &ex
			held++
			w.recordLocked(jb) // a second restart reports the same
		}
		w.jobs[rec.ID] = jb
		w.ended = append(w.ended, rec.ID)
	}
	if len(recs) > 0 {
		w.log.Warn("jobs from before the restart reported again", "ended", len(recs)-held, "stopped_by_the_restart", held)
	}
}
