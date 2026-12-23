package agent

import (
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/worker"
)

func receiptAgent() *Agent {
	n := &Agent{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.opt.Creds = &credentials.Credentials{Principal: "lnk_receiver"}
	n.jobs = newJobs([]string{protocol.ClassCode, protocol.ClassFunction})
	n.remoteJobs = map[string]string{}
	n.relaySources = map[string]relaySource{}
	return n
}

func receiptCodesJob(id, args string) protocol.Job {
	return protocol.Job{ID: id, Class: protocol.ClassCode, Artifact: &protocol.Artifact{Name: codesArtifact, Version: "1.0.0"},
		Args: json.RawMessage(args), TTLMS: 60000, Limits: protocol.JobLimits{WallMS: 30000, CPUMS: 30000, MemBytes: 268435456}}
}

// TestAssignmentReceiptPerHandoff: each job handed to this machine leaves exactly one line in "What happened here"
// naming who handed it over, this machine, the agent and model, and accepted or refused; a resent frame adds none.
func TestAssignmentReceiptPerHandoff(t *testing.T) {
	n := receiptAgent()
	host := receiptName(receiptHost())
	if host == "" {
		host = "this computer"
	}

	n.job(protocol.JobRequest{Job: receiptCodesJob("job_01JAB2C3D4E5F6G7H8J9K00701",
		`{"agent":"claude-code","model":"opus","prompt":"secret plan\nmore","folder":"/home/me/private"}`)})
	n.job(protocol.JobRequest{Job: receiptCodesJob("job_01JAB2C3D4E5F6G7H8J9K00701", `{"agent":"claude-code","model":"opus"}`)})
	if len(n.activity) != 1 {
		t.Fatalf("a resent job wrote another receipt: %+v", n.activity)
	}
	want := "Job handed over by you · to " + host + " · Claude Code, model opus · accepted"
	if got := n.activity[0].Text; got != want {
		t.Fatalf("receipt %q, want %q", got, want)
	}
	if n.activity[0].At.IsZero() {
		t.Fatal("receipt has no time")
	}
	if strings.Contains(n.activity[0].Text, "secret") || strings.Contains(n.activity[0].Text, "private") {
		t.Fatalf("receipt repeats the job's prompt or folder: %q", n.activity[0].Text)
	}

	// Another person's job the worker refuses: refused, with the reason.
	n.jobs.admit = func(protocol.Job, worker.Origin) (string, string) {
		return protocol.FaultUnsupported, "this machine does not run other people's jobs"
	}
	n.job(protocol.JobRequest{For: protocol.JobForOther, Job: receiptCodesJob("job_01JAB2C3D4E5F6G7H8J9K00702", `{"agent":"codex"}`)})
	want = "Job handed over by another person · to " + host + " · Codex, model its default · refused: this machine does not run other people's jobs"
	if len(n.activity) != 2 || n.activity[0].Text != want {
		t.Fatalf("refused receipt %+v, want %q first", n.activity, want)
	}
	n.jobs.admit = nil

	// A job relayed through a grant names the machine and the grant, and a reused id is still refused.
	fn := receiptCodesJob("job_01JAB2C3D4E5F6G7H8J9K00703", `{}`)
	fn.Class, fn.Artifact = protocol.ClassFunction, &protocol.Artifact{Name: "thumbnail", Version: "1.2.0"}
	src := relaySource{to: "lnk_sender", scope: "worker", relay: "rly_one", bodyID: "mrl_one"}
	if err := n.jobRelayed(protocol.JobRequest{Job: fn, Relayed: true}, src); err != nil {
		t.Fatal(err)
	}
	if want = "Job handed over by machine lnk_sender through a grant · to " + host + " · thumbnail 1.2.0 · accepted"; n.activity[0].Text != want {
		t.Fatalf("relayed receipt %q, want %q", n.activity[0].Text, want)
	}
	if err := n.jobRelayed(protocol.JobRequest{Job: fn, Relayed: true}, src); err == nil {
		t.Fatal("a reused job id was accepted")
	}
}

// TestRelayedReceiptDoesNotClaimTheSendersOwner: Network grants worker access to another person's machine too
// (others_may_ask, anyone_may_ask), and the grant names only the machine, so the receipt must not call it "your
// machine".
func TestRelayedReceiptDoesNotClaimTheSendersOwner(t *testing.T) {
	n := receiptAgent()
	fn := receiptCodesJob("job_01JAB2C3D4E5F6G7H8J9K00711", `{}`)
	fn.Class, fn.Artifact = protocol.ClassFunction, &protocol.Artifact{Name: "thumbnail", Version: "1.2.0"}
	if err := n.jobRelayed(protocol.JobRequest{Job: fn, Relayed: true}, relaySource{to: "lnk_someone_else", scope: "worker"}); err != nil {
		t.Fatal(err)
	}
	if got := n.activity[0].Text; strings.Contains(got, "your machine") || !strings.Contains(got, "machine lnk_someone_else through a grant") {
		t.Fatalf("relayed receipt %q claims whose machine sent it", got)
	}
}

// TestRelayedResendWritesNoSecondReceipt: a sender that retries a worker run after its reply timed out, or sends it
// twice at once, reuses the job id. The job runs once and the window keeps its one "accepted" receipt; a second line
// saying "refused" would tell the person a running job was turned down.
func TestRelayedResendWritesNoSecondReceipt(t *testing.T) {
	n := receiptAgent()
	fn := receiptCodesJob("job_01JAB2C3D4E5F6G7H8J9K00712", `{}`)
	fn.Class, fn.Artifact = protocol.ClassFunction, &protocol.Artifact{Name: "thumbnail", Version: "1.2.0"}
	src := relaySource{to: "lnk_sender", scope: "worker", relay: "rly_one", bodyID: "mrl_one"}
	if err := n.jobRelayed(protocol.JobRequest{Job: fn, Relayed: true}, src); err != nil {
		t.Fatal(err)
	}
	retry := src
	retry.bodyID = "mrl_two"
	if err := n.jobRelayed(protocol.JobRequest{Job: fn, Relayed: true}, retry); err == nil {
		t.Fatal("a retried job id was accepted twice")
	}
	if len(n.activity) != 1 || !strings.HasSuffix(n.activity[0].Text, "· accepted") {
		t.Fatalf("a retried relay wrote another receipt: %+v", n.activity)
	}

	// Two relays of one new job at once: one is accepted, and only that one writes a receipt.
	other := receiptCodesJob("job_01JAB2C3D4E5F6G7H8J9K00713", `{}`)
	other.Class, other.Artifact = protocol.ClassFunction, &protocol.Artifact{Name: "thumbnail", Version: "1.2.0"}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = n.jobRelayed(protocol.JobRequest{Job: other, Relayed: true}, src)
		}(i)
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("two relays of one job at once: %v, %v; want exactly one accepted", errs[0], errs[1])
	}
	if len(n.activity) != 2 || !strings.HasSuffix(n.activity[0].Text, "· accepted") {
		t.Fatalf("two relays of one job at once wrote %+v, want one accepted receipt", n.activity)
	}
}

func TestReceiptNameKeepsOneShortLine(t *testing.T) {
	if got := receiptName("  gpt\n5\x00 " + strings.Repeat("x", 80)); strings.ContainsAny(got, "\n\x00") ||
		!strings.HasPrefix(got, "gpt 5 ") || len([]rune(got)) != receiptFieldMax+1 {
		t.Fatalf("receiptName: %q", got)
	}
}
