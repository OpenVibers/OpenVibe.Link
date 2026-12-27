package agent

// Assignment receipts: one line in the window's "What happened here" for each job handed to this machine, written
// when the job frame is answered. It names who handed the job over, the machine it was handed to, the agent and model
// (a Codes task) or the artifact (any other job), and whether it was accepted or refused, with the refusal's reason.
// The time is the line's own. A resent job frame gets the answer it got before and no second receipt, unless its
// refusal (not ready, shutting down) was not remembered and it is decided again. The prompt, the folder and any other
// argument stay in the job.

import (
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/OpenVibers/OpenVibe.Link/internal/panel"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// receiptFieldMax bounds each name a receipt repeats from a job frame.
const receiptFieldMax = 60

// assignmentReceipt is the line for one handed-over job. from is the machine that relayed it, "" for a job from Bot.
func assignmentReceipt(r protocol.JobRequest, from, host string, answer protocol.Message) string {
	who := "you"
	switch {
	case r.Relayed:
		// A grant names the machine only, and Network grants worker access to other people's machines too.
		who = "machine " + orUnknown(receiptName(from)) + " through a grant"
	case r.For != "":
		who = "another person"
	}
	host = receiptName(host)
	if host == "" {
		host = "this computer"
	}
	outcome := "accepted"
	if nk, ok := answer.(protocol.Nack); ok {
		outcome = "refused"
		if reason := receiptName(nk.Message); reason != "" {
			outcome += ": " + reason
		}
	}
	return "Job handed over by " + who + " · to " + host + " · " + receiptWork(r.Job) + " · " + outcome
}

// receiptWork is what the job runs: a Codes task's agent and model, or the artifact and its version.
func receiptWork(j protocol.Job) string {
	if codesJob(j) {
		var args struct {
			Agent string `json:"agent"`
			Model string `json:"model"`
		}
		_ = json.Unmarshal(j.Args, &args)
		agent := receiptName(args.Agent)
		for _, spec := range codesAgentSpecs {
			if spec.ID == agent {
				agent = spec.Name
			}
		}
		if agent == "" {
			agent = "the chosen agent"
		}
		model := receiptName(args.Model)
		if model == "" {
			model = "its default"
		}
		return agent + ", model " + model
	}
	if j.Artifact != nil {
		if name := receiptName(j.Artifact.Name); name != "" {
			if v := receiptName(j.Artifact.Version); v != "" {
				name += " " + v
			}
			return name
		}
	}
	if c := receiptName(j.Class); c != "" {
		return "a " + c + " job"
	}
	return "a job"
}

// receiptName is a frame's value fit for one line: printable, single spaced, at most receiptFieldMax characters.
func receiptName(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if r := []rune(s); len(r) > receiptFieldMax {
		s = string(r[:receiptFieldMax]) + "…"
	}
	return s
}

func orUnknown(s string) string {
	if s == "" {
		return "(unknown)"
	}
	return s
}

// receiptHost is the machine name the window shows for this computer.
func receiptHost() string {
	h, _ := os.Hostname()
	return h
}

// activityLine is one line of "What happened here"; job is set on an accepted assignment receipt only, so a refusal
// never links to a job that holds the same id. task is the Codes task that job named when it was accepted, "" for a
// job that is not Codes': Watch never looks a task up by a job id another job may have held before. receipt is the
// acceptance's own number (receiptSeq), what the line's Stop names: a job id can come back for another job, a receipt
// number never does.
type activityLine struct {
	panel.Activity
	job, task string
	receipt   uint64
}

// addReceipt records an assignment receipt. An accepted one keeps its job id and gets a number of its own, and an older
// line that named the same id lets go of it: one job, one linked receipt.
func (n *Agent) addReceipt(text string, j protocol.Job, accepted bool) {
	jobID := j.ID
	if !accepted || jobID == "" {
		n.addActivity(text)
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for i := range n.activity {
		if n.activity[i].job == jobID {
			n.activity[i].job, n.activity[i].task, n.activity[i].receipt = "", "", 0
		}
	}
	n.receiptSeq++
	n.appendLineLocked(text, jobID, codesTaskOf(j))
	if len(n.activity) > 0 && n.activity[0].job == jobID {
		n.activity[0].receipt = n.receiptSeq
	}
}

// decideReceipted answers a job frame and writes its receipt as one step against stopReceipt: a receipt's Stop that
// checks its line before this job is admitted stops the job before it (or nothing), and one that checks after finds
// its line no longer names the id.
func (n *Agent) decideReceipted(r protocol.JobRequest, from string, receipt func(protocol.Message) string) (answer protocol.Message, accepted bool) {
	n.receiptMu.Lock()
	defer n.receiptMu.Unlock()
	answer, accepted, fresh := n.jobs.decide(r, from)
	if fresh {
		n.addReceipt(receipt(answer), r.Job, accepted)
	}
	return answer, accepted
}

// runningJobID is the id the window's Running list and Stop use for a worker job.
func runningJobID(jobID string) string { return "job:" + jobID }

// receiptStopPrefix starts the id an accepted receipt's Stop names: its acceptance, not its job id.
const receiptStopPrefix = "receipt:"

func receiptStopID(receipt uint64) string { return receiptStopPrefix + strconv.FormatUint(receipt, 10) }

// errReceiptGone answers a receipt's Stop whose acceptance no longer names a job here: the line was dropped, or a later
// job was accepted under the same id. Nothing is stopped; Running lists what runs now.
var errReceiptGone = errors.New("that receipt's job is no longer here: stop what runs now from Running")

// stopReceipt stops the job the receipt numbered id accepted, and only that job: the line must still hold its job (no
// later acceptance of the same id took it) when the stop is sent. A job that ended meanwhile is refused as stopJob
// refuses it.
func (n *Agent) stopReceipt(id string) error {
	num, err := strconv.ParseUint(id, 10, 64)
	if err != nil || num == 0 {
		return errReceiptGone
	}
	n.receiptMu.Lock()
	defer n.receiptMu.Unlock()
	jobID := ""
	n.mu.Lock()
	for _, l := range n.activity {
		if l.receipt == num {
			jobID = l.job
			break
		}
	}
	n.mu.Unlock()
	if jobID == "" {
		return errReceiptGone
	}
	return n.stopJob(jobID)
}

// panelActivity is "What happened here" as the window reads it. Each accepted receipt links to its work, read now:
// Watch is the Codes task the job named (kept after it ends), Stop while the worker has the job admitted or running (not
// once it is stopping or ended), naming the receipt's acceptance so it stops that job and never a later one under the
// same id.
func (n *Agent) panelActivity(st Status) []panel.Activity {
	n.mu.Lock()
	lines := append([]activityLine(nil), n.activity...)
	n.mu.Unlock()
	live := map[string]bool{}
	for _, j := range st.Jobs {
		if j.State == "admitted" || j.State == "running" {
			live[j.ID] = true
		}
	}
	out := make([]panel.Activity, 0, len(lines))
	for _, l := range lines {
		a := l.Activity
		if l.job != "" {
			if live[l.job] && l.receipt != 0 {
				a.Stop = receiptStopID(l.receipt)
			}
			a.Watch = codesTaskPage(l.task)
		}
		out = append(out, a)
	}
	return out
}
