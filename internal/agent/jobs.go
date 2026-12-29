package agent

import (
	"errors"
	"sync"

	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
	"github.com/OpenVibers/OpenVibe.Link/internal/worker"
)

// jobSeenMax bounds how many job ids the Agent remembers answers for.
const jobSeenMax = 1024

// jobs answers job frames: a job is refused unless its class is advertised and admit (the worker) takes it. Running
// jobs live in the worker's own table, not here.
type jobs struct {
	mu      sync.Mutex
	classes []string                    // runtime classes this Agent runs and advertises; empty: none
	answers map[string]protocol.Message // job id → the ack or nack it got, or its job_exit once it ended
	order   []string                    // ids in answers, oldest first
	from    map[string]string           // id in answers → the machine that relayed it, "" for a job from Bot
	// admit reserves an accepted job in the worker or returns the fault and reason to nack it with; nil accepts.
	admit func(protocol.Job, worker.Origin) (fault, reason string)
}

// originOf is whose job a request is: a grant's relay, another person's (the frame's for), or the owner's own.
func originOf(r protocol.JobRequest) worker.Origin {
	switch {
	case r.Relayed:
		return worker.OriginRelayed
	case r.For != "":
		return worker.OriginOther
	}
	return worker.OriginOwner
}

func newJobs(classes []string) *jobs {
	return &jobs{classes: append([]string(nil), classes...), answers: map[string]protocol.Message{}, from: map[string]string{}}
}

func (j *jobs) runtimeClasses() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string(nil), j.classes...)
}

// request answers a job frame. A job id already answered gets the same answer again, never a second acceptance;
// a job whose id is malformed is nacked but not remembered, so junk cannot evict real ids, and a not_ready or
// shutting_down refusal is not remembered, so the same job is decided again once the worker is ready.
func (j *jobs) request(r protocol.JobRequest) (answer protocol.Message, accepted bool) {
	answer, accepted, _ = j.decide(r, "")
	return answer, accepted
}

// decide is request for a job handed over by from (the relaying machine, "" for Bot), and fresh says the job was
// answered now rather than repeated from before. A frame after a refusal that was not remembered is decided again,
// so it is fresh too.
func (j *jobs) decide(r protocol.JobRequest, from string) (answer protocol.Message, accepted, fresh bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	id := r.Job.ID
	if a, ok := j.answers[id]; ok {
		return a, false, false
	}
	fresh = true
	fault, reason := r.Check(j.classes)
	if fault == "" && j.admit != nil {
		fault, reason = j.admit(r.Job, originOf(r))
	}
	if fault != "" {
		answer = protocol.Nack{ID: id, FaultCode: fault, Message: reason}
	} else {
		answer, accepted = protocol.Ack{ID: id}, true
	}
	if !protocol.ValidJobID(id) || (fault == protocol.FaultNotReady || fault == protocol.FaultShuttingDown) {
		return answer, false, fresh
	}
	if len(j.order) >= jobSeenMax {
		delete(j.answers, j.order[0])
		delete(j.from, j.order[0])
		j.order = j.order[1:]
	}
	j.answers[id] = answer
	j.from[id] = from
	j.order = append(j.order, id)
	return answer, accepted, fresh
}

// ended makes a job's job_exit the answer to a resent job frame for it.
func (j *jobs) ended(e protocol.JobExit) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.answers[e.ID]; ok {
		j.answers[e.ID] = e
	}
}

// accepted reports whether id was accepted (and so would be running).
func (j *jobs) accepted(id string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	_, ok := j.answers[id].(protocol.Ack)
	return ok
}

// handedBy is the machine that relayed the job id answered, "" for Bot's; ok is false for an id not remembered.
func (j *jobs) handedBy(id string) (from string, ok bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok = j.answers[id]; ok {
		from = j.from[id]
	}
	return from, ok
}

func (j *jobs) answer(id string) (protocol.Message, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	m, ok := j.answers[id]
	return m, ok
}

// job answers a job frame with ack or nack, keyed by the job id, and runs an accepted job. A job the worker holds is
// answered from it (an ack while it runs, its job_exit once it ended) and never started twice.
func (n *Agent) job(r protocol.JobRequest) {
	if n.worker != nil {
		if m, ok := n.worker.Known(r.Job.ID); ok {
			n.send(m)
			return
		}
	}
	answer, accepted := n.decideReceipted(r, "", func(answer protocol.Message) string {
		return assignmentReceipt(r, "", receiptHost(), answer)
	})
	if nk, ok := answer.(protocol.Nack); ok {
		n.log.Info("job refused", "id", r.Job.ID, "class", r.Job.Class, "reason", nk.Message, "err", r.Err)
	} else if accepted {
		n.log.Info("job accepted", "id", r.Job.ID, "class", r.Job.Class)
	}
	n.send(answer)
	if accepted {
		if n.codes != nil {
			n.codes.accepted(r.Job)
		}
		if n.worker != nil {
			n.worker.Launch(r.Job.ID)
		}
	}
}

// jobRelayed accepts only a fresh worker job. Its owner is recorded before the
// acknowledgement leaves Link, so status and cancel cannot reach Bot jobs or
// jobs started by another machine. Each relayed job answered now, accepted or refused, writes its receipt. A job id
// already answered is refused: the machine that handed it over is retrying (a reply that timed out, or the same run
// sent twice at once) and gets its answer without a second receipt, as a resent job frame from Bot does; any other
// sender handed over a job of its own, and its refusal is written.
func (n *Agent) jobRelayed(r protocol.JobRequest, source relaySource) error {
	id := r.Job.ID
	handed := r
	handed.Relayed = true
	inUse := errors.New("job id is already in use")
	// refused writes the receipt of a refusal unless the same machine handed this id over before.
	refused := func(err error, sameSender bool) error {
		if !sameSender {
			n.addActivity(assignmentReceipt(handed, source.to, receiptHost(), protocol.Nack{ID: id, Message: err.Error()}))
		}
		return err
	}
	sentBefore := func() bool {
		by, ok := n.jobs.handedBy(id)
		return ok && by == source.to
	}
	n.mu.Lock()
	owner, claimed := n.remoteJobs[id]
	n.mu.Unlock()
	if claimed {
		return refused(inUse, owner == source.to)
	}
	if n.worker != nil {
		if _, known := n.worker.Known(id); known {
			return refused(inUse, sentBefore())
		}
	}
	var fresh bool
	answer, accepted := n.decideReceipted(r, source.to, func(answer protocol.Message) string {
		fresh = true
		return assignmentReceipt(handed, source.to, receiptHost(), answer)
	})
	if !accepted {
		if !fresh && !sentBefore() {
			// Another sender's job holds this id: its answer is not this sender's to read.
			return refused(inUse, false)
		}
		if nk, ok := answer.(protocol.Nack); ok {
			return errors.New(nk.Message)
		}
		return inUse
	}
	n.mu.Lock()
	n.remoteJobs[id] = source.to
	n.relaySources[id] = source
	n.mu.Unlock()
	n.send(answer)
	if n.codes != nil {
		n.codes.accepted(r.Job)
	}
	if n.worker != nil {
		n.worker.Launch(id)
	}
	return nil
}

// sendJobFrame sends a worker frame; a job_exit also becomes the answer to a resent job frame.
func (n *Agent) sendJobFrame(m protocol.Message) {
	if e, ok := m.(protocol.JobExit); ok {
		n.jobs.ended(e)
		if n.codes != nil {
			n.codes.ended(e)
		}
	}
	if s, ok := m.(protocol.JobStarted); ok && n.codes != nil {
		n.codes.started(s.ID, s.StartedMS)
	}
	n.send(m)
}

// jobCancel stops an accepted job. An unknown, refused or ended id is ignored, as platform.job-frame@1 says, and no
// frame answers it: an ack keyed by a job id means the job was accepted. An ended job's unacked job_exit is resent.
func (n *Agent) jobCancel(c protocol.JobCancel) {
	if n.worker != nil {
		if !n.worker.Cancel(c.ID) {
			n.log.Debug("job_cancel for a job that is not running ignored", "id", c.ID)
		}
		return
	}
	if !n.jobs.accepted(c.ID) {
		n.log.Debug("job_cancel for a job that is not running ignored", "id", c.ID)
		return
	}
	n.log.Warn("job_cancel: no worker runs jobs on this Agent, nothing to stop", "id", c.ID)
}

// jobStdin hands what the person typed to the running interactive job it names (an agent's sign-in code). Like
// job_cancel it reaches only a job this Link runs; anything else is dropped.
func (n *Agent) jobStdin(s protocol.JobStdin) {
	if n.worker == nil || !protocol.ValidJobID(s.ID) {
		return
	}
	if !n.worker.Input(s.ID, s.Data, s.EOF) {
		n.log.Debug("job_stdin for a job that is not running interactive ignored", "id", s.ID)
	}
}

// stopFault is the fault a job is refused with while the stop latch is set; "" when it is clear.
func stopFault(st safety.LatchState) string {
	switch {
	case st.Local:
		return protocol.FaultLocalStop
	case st.Remote:
		return protocol.FaultEstopped
	}
	return ""
}
