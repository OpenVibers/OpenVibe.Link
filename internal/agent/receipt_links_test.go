package agent

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/panel"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/worker"
)

// receiptLine is the newest of the window's lines whose text contains want.
func receiptLine(t *testing.T, lines []panel.Activity, want string) panel.Activity {
	t.Helper()
	for _, a := range lines {
		if strings.Contains(a.Text, want) {
			return a
		}
	}
	t.Fatalf("no line with %q in %+v", want, lines)
	return panel.Activity{}
}

// TestAssignmentReceiptLinksToItsWork: an accepted receipt carries Watch (its Codes task's page) and, only while the
// worker has the job admitted or running, Stop with the Running list's id. A refused receipt never links, even when
// another job holds the same id, and a job that ended keeps Watch but loses Stop.
func TestAssignmentReceiptLinksToItsWork(t *testing.T) {
	n := receiptAgent()
	n.codes = loadCodesTasks(t.TempDir(), "/home/alex", nil)

	const task = "tsk_01JAB2C3D4E5F6G7H8J9K0M0N1"
	codesJobID, fnJobID := "job_01JAB2C3D4E5F6G7H8J9K00801", "job_01JAB2C3D4E5F6G7H8J9K00802"
	n.job(protocol.JobRequest{Job: receiptCodesJob(codesJobID, `{"agent":"claude-code","model":"opus","task_id":"`+task+`"}`)})

	fn := receiptCodesJob(fnJobID, `{}`)
	fn.Class, fn.Artifact = protocol.ClassFunction, &protocol.Artifact{Name: "thumbnail", Version: "1.2.0"}
	if err := n.jobRelayed(protocol.JobRequest{Job: fn, Relayed: true}, relaySource{to: "lnk_sender", scope: "worker"}); err != nil {
		t.Fatal(err)
	}
	// Another machine hands over a job with the id lnk_sender's job runs under: refused, and its line must not offer
	// to stop lnk_sender's job.
	if err := n.jobRelayed(protocol.JobRequest{Job: fn, Relayed: true}, relaySource{to: "lnk_other", scope: "worker"}); err == nil {
		t.Fatal("a reused job id was accepted")
	}
	// Another person's job the worker refuses.
	n.jobs.admit = func(protocol.Job, worker.Origin) (string, string) {
		return protocol.FaultUnsupported, "this machine does not run other people's jobs"
	}
	n.job(protocol.JobRequest{For: protocol.JobForOther, Job: receiptCodesJob("job_01JAB2C3D4E5F6G7H8J9K00803", `{"task_id":"tsk_01JAB2C3D4E5F6G7H8J9K0M0N2"}`)})
	n.jobs.admit = nil

	running := Status{Jobs: []worker.JobInfo{{ID: codesJobID, State: "running"}, {ID: fnJobID, State: "admitted"}}}
	lines := n.panelActivity(running)
	if len(lines) != 4 {
		t.Fatalf("want four receipts, got %+v", lines)
	}
	codesLine := receiptLine(t, lines, "Claude Code, model opus · accepted")
	if codesLine.Watch != "https://openvibe.codes/tasks/"+task || codesLine.Stop != "job:"+codesJobID {
		t.Fatalf("Codes receipt links %q / %q", codesLine.Watch, codesLine.Stop)
	}
	fnLine := receiptLine(t, lines, "machine lnk_sender through a grant")
	if fnLine.Watch != "" || fnLine.Stop != "job:"+fnJobID {
		t.Fatalf("relayed receipt links %q / %q", fnLine.Watch, fnLine.Stop)
	}
	for _, refused := range []string{"machine lnk_other through a grant", "another person"} {
		if a := receiptLine(t, lines, refused); a.Watch != "" || a.Stop != "" {
			t.Fatalf("refused receipt %q links %q / %q", a.Text, a.Watch, a.Stop)
		}
	}
	// Stop is the id the Running list gives the same job, so the window's stop reaches the same path.
	for _, r := range []panel.Activity{codesLine, fnLine} {
		found := false
		for _, j := range running.Jobs {
			if runningJobID(j.ID) == r.Stop {
				found = true
			}
		}
		if !found {
			t.Fatalf("Stop %q is no Running id", r.Stop)
		}
	}

	// Stopping, then ended: no Stop to press, and the Codes task's page stays.
	for _, st := range []Status{{Jobs: []worker.JobInfo{{ID: codesJobID, State: "stopping"}}}, {}} {
		lines = n.panelActivity(st)
		if c := receiptLine(t, lines, "Claude Code, model opus · accepted"); c.Stop != "" || c.Watch == "" {
			t.Fatalf("after the job left running: %q / %q", c.Watch, c.Stop)
		}
		if f := receiptLine(t, lines, "machine lnk_sender through a grant"); f.Stop != "" {
			t.Fatalf("ended relayed job still offers Stop: %q", f.Stop)
		}
	}

	// A line without links says nothing about them on the wire.
	b, err := json.Marshal(n.panelActivity(Status{})[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"stop"`) || strings.Contains(string(b), `"watch"`) {
		t.Fatalf("an unlinked line carries links: %s", b)
	}
}

// TestOnlyTheNewestReceiptForAJobLinks: a job id that comes back accepted again (remembered answers evicted) moves the
// links to its new receipt; the older line stays as text.
func TestOnlyTheNewestReceiptForAJobLinks(t *testing.T) {
	n := receiptAgent()
	const id = "job_01JAB2C3D4E5F6G7H8J9K00811"
	n.addReceipt("first", protocol.Job{ID: id}, true)
	n.addActivity("Resumed")
	n.addReceipt("second", protocol.Job{ID: id}, true)
	lines := n.panelActivity(Status{Jobs: []worker.JobInfo{{ID: id, State: "running"}}})
	if lines[0].Text != "second" || lines[0].Stop != "job:"+id || lines[2].Text != "first" || lines[2].Stop != "" {
		t.Fatalf("links %+v", lines)
	}
	// A refusal naming the id the running job holds links to nothing and leaves the accepted line its links.
	n.addReceipt("refused", protocol.Job{ID: id}, false)
	lines = n.panelActivity(Status{Jobs: []worker.JobInfo{{ID: id, State: "running"}}})
	if lines[0].Text != "refused" || lines[0].Stop != "" || lines[1].Text != "second" || lines[1].Stop != "job:"+id {
		t.Fatalf("after a refusal: %+v", lines)
	}
}

// TestPanelStateLinksReceipts: GET /panel/api/state is where the window reads the links.
func TestPanelStateLinksReceipts(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))
	const task, id = "tsk_01JAB2C3D4E5F6G7H8J9K0M0N3", "job_01JAB2C3D4E5F6G7H8J9K00821"
	n.addReceipt("Job handed over by you", receiptCodesJob(id, `{"task_id":"`+task+`"}`), true)
	if a := receiptLine(t, n.panelState().Activity, "Job handed over by you"); a.Watch != "https://openvibe.codes/tasks/"+task {
		t.Fatalf("state's receipt has no Watch: %+v", a)
	}
}

// TestReceiptWatchAfterARestart: Watch is the Codes task the accepted job itself named, fixed when it was accepted.
// Today's Codes tasks outlive a restart, the receipts, remembered answers and the worker's table do not: a relayed
// function job reusing the id of a Codes job that ran before the restart must not offer that task's page.
func TestReceiptWatchAfterARestart(t *testing.T) {
	dir := t.TempDir()
	const task = "tsk_01JAB2C3D4E5F6G7H8J9K0M0P1"
	const reused = "job_01JAB2C3D4E5F6G7H8J9K00831"
	before := receiptAgent()
	before.codes = loadCodesTasks(dir, "/home/alex", nil)
	before.job(protocol.JobRequest{Job: receiptCodesJob(reused, `{"agent":"claude-code","task_id":"`+task+`"}`)})
	zero := 0
	before.sendJobFrame(protocol.JobExit{ID: reused, Reason: protocol.ExitExited, Code: &zero})

	n := receiptAgent() // the restart
	n.codes = loadCodesTasks(dir, "/home/alex", nil)
	fn := receiptCodesJob(reused, `{}`)
	fn.Class, fn.Artifact = protocol.ClassFunction, &protocol.Artifact{Name: "thumbnail", Version: "1.2.0"}
	if err := n.jobRelayed(protocol.JobRequest{Job: fn, Relayed: true}, relaySource{to: "lnk_sender", scope: "worker"}); err != nil {
		t.Fatal(err)
	}
	if a := receiptLine(t, n.panelActivity(Status{}), "machine lnk_sender through a grant"); a.Watch != "" {
		t.Fatalf("a relayed function job offers another job's Codes task: %q", a.Watch)
	}
}

// TestReceiptWatchWhenATaskIsHandedOverAgain: Codes handing the same task over again under a new job id gives the task
// to the new job; the first job's line still watches the task it ran.
func TestReceiptWatchWhenATaskIsHandedOverAgain(t *testing.T) {
	n := receiptAgent()
	n.codes = loadCodesTasks(t.TempDir(), "/home/alex", nil)
	const task = "tsk_01JAB2C3D4E5F6G7H8J9K0M0P2"
	first, again := "job_01JAB2C3D4E5F6G7H8J9K00832", "job_01JAB2C3D4E5F6G7H8J9K00833"
	n.job(protocol.JobRequest{Job: receiptCodesJob(first, `{"agent":"claude-code","model":"opus","task_id":"`+task+`"}`)})
	zero := 0
	n.sendJobFrame(protocol.JobExit{ID: first, Reason: protocol.ExitExited, Code: &zero})
	n.job(protocol.JobRequest{Job: receiptCodesJob(again, `{"agent":"codex","task_id":"`+task+`"}`)})
	lines := n.panelActivity(Status{})
	for _, want := range []string{"Claude Code, model opus · accepted", "Codex, model its default · accepted"} {
		if a := receiptLine(t, lines, want); a.Watch != "https://openvibe.codes/tasks/"+task {
			t.Fatalf("%q watches %q", want, a.Watch)
		}
	}
}
