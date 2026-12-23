package agent

// Assignment receipts: one line in the window's "What happened here" for each job handed to this machine, written
// when the job frame is answered. It names who handed the job over, the machine it was handed to, the agent and model
// (a Codes task) or the artifact (any other job), and whether it was accepted or refused, with the refusal's reason.
// The time is the line's own. A resent job frame gets the answer it got before and no second receipt, unless its
// refusal (not ready, shutting down) was not remembered and it is decided again. The prompt, the folder and any other
// argument stay in the job.

import (
	"encoding/json"
	"os"
	"strings"
	"unicode"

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
