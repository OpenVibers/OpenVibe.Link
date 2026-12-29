// Package worker runs `function`, `code` and `linux` jobs (OpenVibe.Contracts platform.job@1) from the control link. It
// runs only the functions the owner declared in the local config, each job as one child process in a sandbox: its own
// process group, user, mount, network (no network at all), PID, IPC, UTS and cgroup namespaces, a private read-only root
// holding only the system paths and the function's artifact, its own cgroup v2 (cpu, memory, pids, io), rlimits,
// no_new_privs and a seccomp allowlist, with a scrubbed environment and a fresh /tmp. It kills a job at its ttl, at its
// limits, on job_cancel and while the stop latch is set. It never runs a job with less isolation: a job whose sandbox
// cannot be set up fails without running, and a Link whose boot-time Probe fails does not advertise the class.
// docs/worker.md has the model and its limits.
package worker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

const (
	chunkBytes  = 16 << 10  // the most stdout bytes one job_stdout carries
	resultBytes = 256 << 10 // the most bytes of result a function may write to fd 3
	sampleEvery = 200 * time.Millisecond
	endedMax    = 1024 // ended jobs kept for their job_exit until job_exit_ack
)

// Worker runs function jobs and sends their frames with send.
type Worker struct {
	cfg  config.WorkerConfig
	caps config.WorkerCaps
	send func(protocol.Message)
	log  *slog.Logger

	// isolate puts a job's command in its sandbox; tests replace it to stand for a kernel that cannot.
	isolate isolateFunc
	// mediaRT carries the worker.media requests; nil is http.DefaultTransport (tests trust their own server with it).
	mediaRT http.RoundTripper

	mu      sync.Mutex
	stopped string          // the fault code while the stop latch is set; "" when clear
	closed  bool            // shutting down
	jobs    map[string]*job // admitted, running, or ended with its job_exit not yet acked
	ended   []string        // ids of ended jobs in jobs, oldest first
	wg      sync.WaitGroup
}

// isolateFunc turns a job's command into the start of its sandbox.
type isolateFunc func(*exec.Cmd, config.WorkerConfig, plan) (*sandbox, error)

// SandboxArg is the Link's command that starts a job's tool in the Windows sandbox (SandboxMain; worker_windows.go).
const SandboxArg = "job-sandbox"

// plan is what isolate needs to know of a job besides its command.
type plan struct {
	root   string                // the host directory (empty, the job's) its private root is mounted on
	fn     config.FunctionConfig // zero for the probe
	limits protocol.JobLimits
	egress string // the job's network policy (egressFor); "" is none
	// inputs are the names of the files fetched into root, which the sandbox copies into the job's working directory
	// before covering root with the private root.
	inputs []string
	// planLogins are the names (paths under the home) of the owner's plan logins staged in root, which the sandbox
	// copies read-only into the job's working directory. Empty unless the owner named them (worker.plan_logins).
	planLogins []string
	// persist is the host directory of the person's persistent sandbox, bound read-write at SandboxMount; "" for none.
	persist string
}

// egressFor is the network policy a job runs under: the stricter of the net the job names and the host's worker.egress,
// which must be the host's own, the only ruleset its veth is written with. A net of deny (or none, the same policy as
// the Link spells it), which is also what an absent net means in platform.job@1, runs under no network whatever the
// host allows: the contract's default is deny and the Link never widens it. A named public runs under a public or
// openvibe-only host's policy; a named openvibe-only needs an openvibe-only host (a public one has no egress_allow to
// restrict it to). Anything else, a host under none (or no worker.egress, the same) included, refuses the job at
// Admit rather than running it with less, or more, than was asked.
func egressFor(host, net string) (string, bool) {
	switch net {
	case "", protocol.NetDeny, protocol.NetNone:
		return "", true
	case protocol.NetPublic:
		if host == config.EgressPublic || host == config.EgressOpenVibeOnly {
			return host, true
		}
	case protocol.NetOpenVibeOnly:
		if host == config.EgressOpenVibeOnly {
			return host, true
		}
	}
	return "", false
}

// Origin is whose job a worker runs: the machine owner's own (from Bot), another person's (from Bot, where the owner
// turned worker.serve_others on), or another machine's (through an access grant). Only the owner's own job may get the
// owner's plan logins.
type Origin int

const (
	OriginOwner Origin = iota
	OriginOther
	OriginRelayed
)

type job struct {
	origin   Origin
	req      protocol.Job
	fn       config.FunctionConfig
	received time.Time
	ttl      time.Duration
	limits   protocol.JobLimits // the job's, clamped to the local caps

	reason    string      // why it was killed (the first reason wins); "" while nothing killed it
	launched  bool        // Launch was called
	started   bool        // job_started was sent (its CPU limit is set)
	proc      *os.Process // set while the process runs
	abort     func()      // cancels its worker.media requests; set while it fetches its inputs or uploads its result
	startedMS int64
	exit      *protocol.JobExit // set once it ended

	sandbox string         // the person's persistent sandbox id ("" for none)
	stdin   io.WriteCloser // an interactive job's open stdin, while it runs
}

// SandboxMount is where a job sees its person's persistent sandbox.
const SandboxMount = "/sandbox"

// sandboxDir is the host directory of the job's persistent sandbox, made (0700, the jobs' user's) by the person's first
// job; "" when the entry keeps none, the job has none, or the machine has no sandboxes directory.
func (w *Worker) sandboxDir(jb *job) (string, error) {
	if !jb.fn.Sandbox || jb.sandbox == "" || w.cfg.SandboxesDir == "" || !sandboxSupported {
		return "", nil
	}
	// The directory of sandboxes is passed through, never listed (0711): the job's user (worker.run_as) reaches its own
	// sandbox in it without seeing whose others there are. Each sandbox is its person's jobs' alone (0700).
	if err := os.MkdirAll(w.cfg.SandboxesDir, 0o711); err != nil {
		return "", err
	}
	if fi, err := os.Stat(w.cfg.SandboxesDir); err == nil && fi.Mode().Perm()&0o001 == 0 {
		if err := os.Chmod(w.cfg.SandboxesDir, fi.Mode().Perm()|0o001); err != nil {
			return "", err
		}
	}
	dir := filepath.Join(w.cfg.SandboxesDir, jb.sandbox)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if r := w.cfg.RunAs; r != nil {
		if err := os.Chown(dir, int(r.UID), int(r.GID)); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// Input writes what the person typed to a running interactive job (job_stdin); false when no such job is running, or
// it is not interactive, or its stdin is closed.
func (w *Worker) Input(id, data string, eof bool) bool {
	if len(data) > protocol.JobStdinMax {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	jb, ok := w.jobs[id]
	if !ok || jb.stdin == nil || jb.exit != nil {
		return false
	}
	if data != "" {
		if _, err := io.WriteString(jb.stdin, data); err != nil {
			return false
		}
	}
	if eof {
		_ = jb.stdin.Close()
		jb.stdin = nil
	}
	return true
}

// New returns a Worker for cfg. It runs nothing until Probe has passed and a job is admitted and launched.
func New(cfg config.WorkerConfig, send func(protocol.Message), log *slog.Logger) *Worker {
	if log == nil {
		log = slog.Default()
	}
	w := &Worker{cfg: cfg, caps: cfg.Caps.WithDefaults(), send: send, log: log, isolate: isolate, jobs: map[string]*job{}}
	w.recoverLedger()
	return w
}

// Probe starts a process the way a job is started and checks every control of the sandbox (docs/worker.md). The class
// must not be advertised when Probe fails.
func (w *Worker) Probe() error { return probe(w.cfg, w.isolate) }

// Admit reserves a job, or returns the fault code and reason to nack it with. It runs nothing (Launch does, once the
// ack is out). An id the worker already holds is admitted again without a second reservation.
func (w *Worker) Admit(j protocol.Job) (fault, reason string) { return w.AdmitFrom(j, OriginOwner) }

// AdmitFrom is Admit for a job of that origin: another person's job is refused unless the owner turned
// worker.serve_others on, and neither it nor a relayed one ever gets the owner's plan logins (execute).
func (w *Worker) AdmitFrom(j protocol.Job, origin Origin) (fault, reason string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.jobs[j.ID]; ok {
		return "", ""
	}
	if w.stopped != "" {
		return w.stopped, protocol.JobStopped
	}
	if w.closed {
		return protocol.FaultShuttingDown, protocol.JobNotAvailable
	}
	if j.Class != protocol.ClassFunction && j.Class != protocol.ClassCode && j.Class != protocol.ClassLinux {
		return protocol.FaultUnsupported, protocol.JobNotAvailable
	}
	if origin == OriginOther && !w.cfg.ServeOthers {
		return protocol.FaultNotAllowed, protocol.JobOthersRefused
	}
	// inputs are fetched by the Link and checked against their digests before the job starts (platform.job@1): with
	// worker.media's token, or (v0.83) with no credential from Media's public address when they are public or unlisted.
	// A Link that opted out of the second (no_public_inputs) and has no worker.media refuses a job naming inputs, never
	// running it with the files and the digest check silently dropped.
	if len(j.Inputs) > 0 && !w.cfg.Media.Enabled && w.cfg.Media.NoPublicInputs {
		return protocol.FaultUnsupported, protocol.JobInputsRefused
	}
	if !protocol.ValidJobInputs(j.Inputs) {
		return protocol.FaultBadValue, protocol.JobBadInputs
	}
	// The person's sandbox: the dispatcher's opaque id, or the owner's own for the owner's job. Another person's job
	// without an id, or a relayed one, gets none (it runs as before, keeping nothing).
	sandbox := ""
	switch {
	case j.Sandbox != "" && !protocol.ValidSandbox(j.Sandbox):
		return protocol.FaultBadValue, protocol.JobBadSandbox
	case j.Sandbox != "" && origin != OriginRelayed:
		sandbox = j.Sandbox
	case j.Sandbox == "" && origin == OriginOwner:
		sandbox = protocol.SandboxOwner
	}
	if _, ok := egressFor(w.cfg.Egress, j.Net); !ok {
		return protocol.FaultUnsupported, protocol.JobNetUnsupported
	}
	fn, ok := w.entry(j.Class, j.Artifact)
	if !ok {
		return protocol.FaultUnsupported, protocol.JobUnknownArtifact
	}
	running := 0
	for _, jb := range w.jobs {
		if jb.exit == nil {
			running++
		}
	}
	// One more for the owner's own interactive job (a sign-in, a session they type to; 12-10, plan 8.9: test jobs filled
	// ov-node-01's slots and its owner's Claude Code sign-in was refused "worker busy"): a machine full of batch work
	// still answers its owner, one such job at a time.
	extra := 0
	if origin == OriginOwner && fn.Interactive {
		extra = 1
	}
	if running >= w.caps.MaxJobs+extra {
		return protocol.FaultNotReady, protocol.JobBusy
	}
	w.jobs[j.ID] = &job{origin: origin, req: j, fn: fn, sandbox: sandbox, received: time.Now(), ttl: ms(min(j.TTLMS, w.caps.MaxTTLMS)),
		limits: protocol.JobLimits{WallMS: min(j.Limits.WallMS, w.caps.MaxWallMS), CPUMS: min(j.Limits.CPUMS, w.caps.MaxCPUMS),
			MemBytes: min(j.Limits.MemBytes, w.caps.MaxMemBytes)}}
	w.recordLocked(w.jobs[j.ID]) // before the ack goes out
	return "", ""
}

// entry finds the declared artifact that implements class: a code job never runs a function entry, nor the reverse.
// The version is the one asked for, or a later one of the same major (versionServes): a runner the Link brings up to its
// own version (skills.Refresh) keeps serving the jobs that name the version before.
func (w *Worker) entry(class string, a *protocol.Artifact) (config.FunctionConfig, bool) {
	if a == nil {
		return config.FunctionConfig{}, false
	}
	for _, f := range w.cfg.Functions {
		if f.Name == a.Name && f.Version == a.Version && f.EffectiveClass() == class {
			return f, true
		}
	}
	for _, f := range w.cfg.Functions {
		if f.Name == a.Name && f.EffectiveClass() == class && versionServes(f.Version, a.Version) {
			return f, true
		}
	}
	return config.FunctionConfig{}, false
}

// versionServes says whether a function declared at version declared serves a job that asks for asked: the same
// version, or a later minor or patch of the same major, as semantic versioning promises (1.2.0 serves 1.0.0 and 1.1.3;
// never 1.2.1, 2.0.0, or anything at 0.x, where nothing is promised). Both are plain MAJOR.MINOR.PATCH.
func versionServes(declared, asked string) bool {
	if declared == asked {
		return true
	}
	d, ok := semver3(declared)
	q, ok2 := semver3(asked)
	if !ok || !ok2 || d[0] != q[0] || d[0] == 0 {
		return false
	}
	if d[1] != q[1] {
		return d[1] > q[1]
	}
	return d[2] >= q[2]
}

func semver3(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		if p == "" || len(p) > 6 || (len(p) > 1 && p[0] == '0') {
			return out, false
		}
		n := 0
		for _, c := range p {
			if c < '0' || c > '9' {
				return out, false
			}
			n = n*10 + int(c-'0')
		}
		out[i] = n
	}
	return out, true
}

// Classes is the runtime classes the declared entries implement, in the order of protocol.RuntimeClasses: none
// when no entry is declared.
func (w *Worker) Classes() []string {
	var out []string
	for _, c := range protocol.RuntimeClasses {
		for _, f := range w.cfg.Functions {
			if f.EffectiveClass() == c {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// Launch runs an admitted job on its own goroutine. A job already launched, or unknown, is left alone.
func (w *Worker) Launch(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	jb, ok := w.jobs[id]
	if !ok || jb.launched || w.closed {
		return
	}
	jb.launched = true
	w.wg.Add(1)
	go w.run(jb)
}

// Known returns what a resent job frame for id is answered with: an ack while the job waits or runs, its job_exit
// once it ended (until job_exit_ack).
func (w *Worker) Known(id string) (protocol.Message, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	jb, ok := w.jobs[id]
	switch {
	case !ok:
		return nil, false
	case jb.exit != nil:
		return *jb.exit, true
	}
	return protocol.Ack{ID: id}, true
}

// Cancel kills a job (its job_exit says cancelled; one not started yet never starts). For an ended job whose job_exit
// is not acked yet it resends that job_exit. An unknown id is ignored; Cancel reports whether id was known.
func (w *Worker) Cancel(id string) bool {
	w.mu.Lock()
	jb, ok := w.jobs[id]
	var resend *protocol.JobExit
	if ok {
		resend = jb.exit
		w.killLocked(jb, protocol.ExitCancelled)
	}
	w.mu.Unlock()
	if resend != nil {
		w.send(*resend)
	}
	return ok
}

// CancelOutcome is what CancelHeld found for a job id.
type CancelOutcome int

const (
	CancelUnknown  CancelOutcome = iota // the worker holds no job with that id (never here, or forgotten once acked)
	CancelEnded                         // the job already ended; nothing was stopped and its job_exit is not resent
	CancelStopping                      // the job was already being stopped (a cancel, the stop latch, a limit)
	CancelStopped                       // this call stopped it: its job_exit will say cancelled
)

// CancelHeld is Cancel for a person's own stop: it looks at the job and stops it under one lock, so an answer can never
// say "stopped" for a job that ended or was forgotten between a check and the cancel.
func (w *Worker) CancelHeld(id string) CancelOutcome {
	w.mu.Lock()
	defer w.mu.Unlock()
	jb, ok := w.jobs[id]
	switch {
	case !ok:
		return CancelUnknown
	case jb.exit != nil:
		return CancelEnded
	case jb.reason != "":
		return CancelStopping
	}
	w.killLocked(jb, protocol.ExitCancelled)
	return CancelStopped
}

// ExitAck forgets an ended job: its usage is recorded, so its job_exit is not resent any more.
func (w *Worker) ExitAck(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if jb, ok := w.jobs[id]; !ok || jb.exit == nil {
		return
	}
	delete(w.jobs, id)
	w.forgetLocked(id)
	for i, e := range w.ended {
		if e == id {
			w.ended = append(w.ended[:i], w.ended[i+1:]...)
			break
		}
	}
}

// SetStopped follows the stop latch (the stop or the local stop). A fault code kills every job at once (job_exit
// says stopped) and refuses new ones with that fault until SetStopped("").
func (w *Worker) SetStopped(fault string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = fault
	if fault == "" {
		return
	}
	for _, jb := range w.jobs {
		w.killLocked(jb, protocol.ExitStopped)
	}
}

// JobInfo is a job that has not ended, as `openvibe-link status` lists it.
type JobInfo struct {
	ID        string `json:"id"`
	Function  string `json:"function"` // name@version
	State     string `json:"state"`    // admitted (not started yet), running, or stopping (killed, not ended yet)
	StartedMS int64  `json:"started_ms,omitempty"`
}

// Jobs lists the jobs admitted or running, by id; ended jobs are not listed. Never nil.
func (w *Worker) Jobs() []JobInfo {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []JobInfo{}
	for _, jb := range w.jobs {
		if jb.exit != nil {
			continue
		}
		i := JobInfo{ID: jb.req.ID, Function: jb.fn.Name + "@" + jb.fn.Version, State: "admitted"}
		if jb.started {
			i.State, i.StartedMS = "running", jb.startedMS
		}
		if jb.reason != "" {
			i.State = "stopping"
		}
		out = append(out, i)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out
}

// Resend sends again, after a reconnect, job_started for every running job and job_exit for every ended job whose
// job_exit is not acked yet.
func (w *Worker) Resend() {
	w.mu.Lock()
	var msgs []protocol.Message
	for _, jb := range w.jobs {
		if jb.exit == nil && jb.started && jb.proc != nil {
			msgs = append(msgs, protocol.JobStarted{ID: jb.req.ID, StartedMS: jb.startedMS})
		}
	}
	for _, id := range w.ended {
		msgs = append(msgs, *w.jobs[id].exit)
	}
	w.mu.Unlock()
	for _, m := range msgs {
		w.send(m)
	}
}

// Close kills every job (job_exit says stopped), refuses new ones and waits up to 5 s for them to end. A job admitted
// but not launched yet never will be: its job_exit (stopped) is sent here.
func (w *Worker) Close() {
	w.mu.Lock()
	w.closed = true
	var never []protocol.JobExit
	for _, jb := range w.jobs {
		w.killLocked(jb, protocol.ExitStopped)
		if jb.exit == nil && !jb.launched {
			ex := notRun(jb.req.ID, protocol.ExitStopped)
			w.endLocked(jb, ex)
			never = append(never, ex)
		}
	}
	w.mu.Unlock()
	for _, ex := range never {
		w.send(ex)
	}
	done := make(chan struct{})
	go func() { w.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		w.log.Error("jobs did not end within 5 s of being killed")
	}
}

func (w *Worker) kill(jb *job, reason string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.killLocked(jb, reason)
}

// killLocked records why jb is killed and SIGKILLs its process group; a job not started yet then never starts.
func (w *Worker) killLocked(jb *job, reason string) {
	if jb.exit != nil {
		return
	}
	if jb.reason == "" {
		jb.reason = reason
	}
	if jb.proc != nil {
		killGroup(jb.proc)
	}
	if jb.abort != nil {
		jb.abort()
	}
}

func (w *Worker) run(jb *job) {
	defer w.wg.Done()
	ex := w.execute(jb)
	w.mu.Lock()
	w.endLocked(jb, ex)
	w.mu.Unlock()
	w.log.Info("job ended", "id", ex.ID, "reason", ex.Reason, "wall_ms", ex.Usage.WallMS)
	w.send(ex)
}

// endLocked records jb's job_exit, kept until job_exit_ack; past endedMax the oldest ended jobs are forgotten.
func (w *Worker) endLocked(jb *job, ex protocol.JobExit) {
	jb.exit = &ex
	w.recordLocked(jb)
	w.ended = append(w.ended, ex.ID)
	for len(w.ended) > endedMax {
		delete(w.jobs, w.ended[0])
		w.forgetLocked(w.ended[0])
		w.ended = w.ended[1:]
	}
}

// exitDetail is a failed job_exit's detail: the error in plain words for the person whose job it was (11-28: a job
// that never ran ended "failed" with nothing else, so Codes moved the person's task to another model without a
// reason). The home directory reads as ~, whitespace is one space, and it stops at 500 characters (the contract's cap).
func exitDetail(err error) string {
	s := err.Error()
	if home, e := os.UserHomeDir(); e == nil && len(home) > 1 {
		s = strings.ReplaceAll(s, home, "~")
	}
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 500 {
		s = string(r[:499]) + "…"
	}
	return s
}

// notRun is the job_exit of a job whose process never ran: no code, no result, no usage.
func notRun(id, reason string) protocol.JobExit {
	return protocol.JobExit{ID: id, Reason: reason, Result: json.RawMessage("null")}
}

// execute runs jb's process to its end and returns its job_exit.
func (w *Worker) execute(jb *job) protocol.JobExit {
	id := jb.req.ID
	never := func(reason string, err error) protocol.JobExit {
		ex := notRun(id, reason)
		if err != nil {
			w.log.Error("job not run", "id", id, "err", err)
			if reason == protocol.ExitFailed {
				ex.Detail = exitDetail(err)
			}
		}
		return ex
	}
	w.mu.Lock()
	reason := jb.reason
	w.mu.Unlock()
	if reason != "" { // cancelled or stopped before it started
		return never(reason, nil)
	}
	dir, err := os.MkdirTemp("", "openvibe-job-")
	if err != nil {
		return never(protocol.ExitFailed, err)
	}
	defer os.RemoveAll(dir)
	// Every input is fetched and checked before anything of the job runs: one that fails ends it failed, never started.
	inputs, err := w.fetchInputs(jb, dir)
	if err != nil {
		w.mu.Lock()
		reason := jb.reason
		w.mu.Unlock()
		if reason != "" {
			return never(reason, nil)
		}
		return never(protocol.ExitFailed, err)
	}
	// The owner's plan logins go only to the owner's own job: never to another person's (worker.serve_others), nor to a
	// job another machine sent through a grant, whose prompt could read them.
	logins := w.cfg.PlanLogins
	if jb.origin != OriginOwner {
		logins = nil
	}
	planLogins, err := stageJobPlanLogins(jb.fn, logins, dir)
	if err != nil {
		return never(protocol.ExitFailed, err)
	}
	if r := w.cfg.RunAs; r != nil {
		for _, p := range append(append([]string{"."}, inputs...), planLogins...) { // the job's user reads its inputs to copy them
			if err := os.Chown(filepath.Join(dir, p), int(r.UID), int(r.GID)); err != nil {
				return never(protocol.ExitFailed, err)
			}
		}
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return never(protocol.ExitFailed, err)
	}
	defer outR.Close()
	resR, resW, err := os.Pipe()
	if err != nil {
		outW.Close()
		return never(protocol.ExitFailed, err)
	}
	defer resR.Close()
	// dir is only the mount point of the job's private root; it works in a fresh directory of the same name in its
	// own /tmp.
	work := workDir(dir)
	cmd := exec.Command(jb.fn.Command[0], jb.fn.Command[1:]...)
	cmd.Dir, cmd.Env = work, jobEnv(jb.fn, work, id, jb.origin)
	// The person's persistent sandbox (an entry that keeps one, a job that has one): made by their first job.
	persist, err := w.sandboxDir(jb)
	if err != nil {
		return never(protocol.ExitFailed, err)
	}
	if persist != "" {
		cmd.Env = append(cmd.Env, "OPENVIBE_SANDBOX="+SandboxMount)
	}
	args := append(append([]byte(nil), jb.req.Args...), '\n')
	var inW *os.File
	if jb.fn.Interactive {
		// An interactive job's stdin stays open after its args: job_stdin frames write to it (Input) until it ends.
		inR, iw, err := os.Pipe()
		if err != nil {
			return never(protocol.ExitFailed, err)
		}
		defer inR.Close()
		inW = iw
		cmd.Stdin = inR
	} else {
		cmd.Stdin = bytes.NewReader(args)
	}
	cmd.Stdout, cmd.ExtraFiles = outW, []*os.File{resW}
	egress, _ := egressFor(w.cfg.Egress, jb.req.Net) // Admit refused what the host cannot enforce
	sb, err := w.isolate(cmd, w.cfg, plan{root: dir, fn: jb.fn, limits: jb.limits, egress: egress, inputs: inputs, planLogins: planLogins, persist: persist})
	if err != nil {
		outW.Close()
		resW.Close()
		return never(protocol.ExitFailed, err)
	}
	defer sb.close()

	w.mu.Lock()
	if jb.reason == "" && time.Since(jb.received) >= jb.ttl {
		jb.reason = protocol.ExitTTL
	}
	reason = jb.reason
	var start time.Time
	if reason == "" {
		err = cmd.Start()
		start = time.Now()
		if err == nil {
			jb.proc, jb.startedMS = cmd.Process, start.UnixMilli()
		}
	}
	w.mu.Unlock()
	outW.Close()
	resW.Close()
	sb.started()
	if reason != "" {
		return never(reason, nil)
	}
	if err != nil {
		return never(protocol.ExitFailed, err)
	}
	pid := cmd.Process.Pid
	// job_started only once the function runs confined and RLIMIT_CPU is set (both while the sandbox init waits to
	// execute it, so it cannot have exited yet); otherwise the job is killed and ends failed (or as it was killed
	// meanwhile) without it.
	err = sb.ready(pid)
	if err == nil {
		err = limitCPU(pid, jb.limits.CPUMS)
	}
	if err == nil {
		err = sb.run()
	}
	if err != nil {
		w.mu.Lock()
		killGroup(cmd.Process)
		jb.proc = nil
		reason = jb.reason
		w.mu.Unlock()
		_ = cmd.Wait()
		if reason != "" {
			return never(reason, nil)
		}
		return never(protocol.ExitFailed, fmt.Errorf("it could not run confined: %w", err))
	}
	w.mu.Lock()
	jb.started = true
	w.recordLocked(jb)
	if inW != nil {
		jb.stdin = inW
	}
	w.mu.Unlock()
	if inW != nil {
		go func() { _, _ = inW.Write(args) }() // its args first, as every job gets them
		defer func() {
			w.mu.Lock()
			if jb.stdin != nil {
				_ = jb.stdin.Close()
				jb.stdin = nil
			}
			w.mu.Unlock()
		}()
	}
	w.send(protocol.JobStarted{ID: id, StartedMS: jb.startedMS})

	stop, watched := make(chan struct{}), make(chan accounting, 1)
	go func() { watched <- w.watch(jb, pid, start, stop) }()
	var result []byte
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); w.pump(jb, outR) }()
	go func() { defer readers.Done(); result = w.readResult(jb, resR) }()
	readers.Wait()
	_ = cmd.Wait()
	if f := sb.resultFile(); f != "" && len(result) == 0 { // Windows: no fd 3, the runner wrote its result to a file
		if fh, err := os.Open(f); err == nil {
			result = w.readResult(jb, fh)
			fh.Close()
		}
	}
	wall := time.Since(start)
	close(stop)
	acc := <-watched

	w.mu.Lock()
	reason = jb.reason
	jb.proc = nil
	w.mu.Unlock()
	code, cpuLimit := exitStatus(cmd.ProcessState)
	if reason == "" {
		reason = protocol.ExitExited
		if cpuLimit || sb.oomKilled() {
			reason = protocol.ExitLimit
		}
	}
	ex := protocol.JobExit{ID: id, Reason: reason, Code: code, Result: json.RawMessage("null")}
	if r := bytes.TrimSpace(result); reason == protocol.ExitExited && code != nil && *code == 0 && len(r) > 0 && json.Valid(r) {
		if ex.Result, err = w.storeResult(jb, r); err != nil {
			w.log.Error("job result not stored", "id", id, "err", err)
			w.mu.Lock()
			ex.Reason, ex.Result = cmp.Or(jb.reason, protocol.ExitFailed), json.RawMessage("null") // killed meanwhile, or failed
			w.mu.Unlock()
		}
	}
	// wall_ms is at least (n+1) s for every usage second n already sent, as platform.job-frame@1 requires.
	wallMS := max(wall.Milliseconds(), acc.seconds*1000)
	cpuMS := max(acc.cpuMS, (cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()).Milliseconds())
	mem := max(acc.memPeak, maxRSS(cmd.ProcessState))
	started := jb.startedMS
	ex.Usage = protocol.JobExitUsage{StartedMS: &started, WallMS: wallMS, CPUMS: &cpuMS, MemPeakBytes: &mem}
	return ex
}

// accounting is what watch measured: usage seconds sent, and the CPU time and peak resident memory sampled.
type accounting struct{ seconds, cpuMS, memPeak int64 }

// watch is a job's watchdog until stop closes: it kills the job at its ttl (from receipt), at wall_ms (from start)
// and when sampled CPU time or resident memory exceed the limits, and sends job_usage for every wall-clock second
// once it has fully elapsed.
func (w *Worker) watch(jb *job, pid int, start time.Time, stop <-chan struct{}) accounting {
	var acc accounting
	ttl := time.NewTimer(time.Until(jb.received.Add(jb.ttl)))
	defer ttl.Stop()
	wall := time.NewTimer(time.Until(start.Add(ms(jb.limits.WallMS))))
	defer wall.Stop()
	usage := time.NewTimer(time.Until(start.Add(time.Second)))
	defer usage.Stop()
	tick := time.NewTicker(sampleEvery)
	defer tick.Stop()
	var ns string
	var lastCPU int64
	sample := func() {
		if ns == "" {
			ns, _ = pidNS(pid)
		}
		cpu, rss, err := sampleProcs(pid, ns)
		if err != nil {
			return
		}
		acc.cpuMS, acc.memPeak = max(acc.cpuMS, cpu), max(acc.memPeak, rss)
		if acc.cpuMS > jb.limits.CPUMS || rss > jb.limits.MemBytes {
			w.kill(jb, protocol.ExitLimit)
		}
	}
	sample()
	for {
		select {
		case <-stop:
			return acc
		case <-ttl.C:
			w.kill(jb, protocol.ExitTTL)
		case <-wall.C:
			w.kill(jb, protocol.ExitLimit)
		case <-tick.C:
			sample()
		case <-usage.C:
			for time.Since(start) >= time.Duration(acc.seconds+1)*time.Second {
				cpu := acc.cpuMS - lastCPU
				lastCPU = acc.cpuMS
				w.send(protocol.JobUsage{ID: jb.req.ID, StartedMS: jb.startedMS, Second: acc.seconds, CPUMS: &cpu})
				acc.seconds++
			}
			usage.Reset(time.Until(start.Add(time.Duration(acc.seconds+1) * time.Second)))
		}
	}
}

// pump sends the job's stdout as job_stdout chunks, never splitting a UTF-8 sequence, and kills the job (limit) once
// it wrote more than max_output_bytes; the excess is read and dropped. Invalid bytes become U+FFFD first, and both
// bounds count the bytes sent: each chunk is at most chunkBytes and all of them together at most max_output_bytes.
func (w *Worker) pump(jb *job, r io.Reader) {
	buf := make([]byte, chunkBytes)
	var carry []byte
	left := w.caps.MaxOutputBytes
	var seq uint64
	over := false
	// emit sends b's complete runes, as valid UTF-8, in chunks within both bounds; it sets over at the output cap.
	emit := func(b []byte) {
		s := strings.ToValidUTF8(string(b), "�")
		for len(s) > 0 && !over {
			n := min(len(s), chunkBytes)
			if int64(n) > left {
				n, over = int(left), true
			}
			for n < len(s) && n > 0 && !utf8.RuneStart(s[n]) {
				n--
			}
			if n > 0 {
				seq++
				w.send(protocol.JobStdout{ID: jb.req.ID, ChunkSeq: seq, Chunk: s[:n]})
				left -= int64(n)
			}
			s = s[n:]
		}
		if over {
			w.kill(jb, protocol.ExitLimit)
		}
	}
	for {
		n, err := r.Read(buf)
		if n > 0 && !over {
			b := append(carry, buf[:n]...)
			cut := completeRunes(b)
			emit(b[:cut])
			carry = append([]byte(nil), b[cut:]...)
		}
		if err != nil {
			if len(carry) > 0 && !over {
				emit(carry)
			}
			return
		}
	}
}

// completeRunes is how many leading bytes of b end on a rune boundary: a rune cut by the end of a read waits for
// the next read. Invalid bytes count as complete (they become U+FFFD).
func completeRunes(b []byte) int {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if utf8.FullRune(b[i:]) {
				return len(b)
			}
			return i
		}
	}
	return len(b)
}

// readResult reads what the function writes to fd 3, its result; more than resultBytes kills the job (limit), or with
// worker.media on, more than its max_bytes (storeResult uploads a result over resultBytes).
func (w *Worker) readResult(jb *job, r io.Reader) []byte {
	limit := int64(resultBytes)
	if w.cfg.Media.Enabled {
		limit = max(limit, w.cfg.Media.WithDefaults().MaxBytes)
	}
	b, _ := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(b)) > limit {
		w.kill(jb, protocol.ExitLimit)
		_, _ = io.Copy(io.Discard, r)
		return nil
	}
	return b
}

// mediaClient returns jb's worker.media client, bounded by its ttl from receipt, and the context its requests run
// in, which killing jb cancels; done releases it.
func (w *Worker) mediaClient(jb *job) (c *mediaClient, ctx context.Context, done func(), err error) {
	if c, err = newMediaClient(w.cfg.Media, w.mediaRT, jb.received.Add(jb.ttl)); err != nil {
		return nil, nil, nil, err
	}
	if ctx, done, err = w.jobContext(jb); err != nil {
		return nil, nil, nil, err
	}
	return c, ctx, done, nil
}

// jobContext is the context of jb's Media requests: its ttl from receipt, cancelled when the job is killed.
func (w *Worker) jobContext(jb *job) (context.Context, func(), error) {
	ctx, cancel := context.WithDeadline(context.Background(), jb.received.Add(jb.ttl))
	w.mu.Lock()
	defer w.mu.Unlock()
	if jb.reason != "" {
		cancel()
		return nil, nil, fmt.Errorf("killed (%s)", jb.reason)
	}
	jb.abort = cancel
	return ctx, func() {
		w.mu.Lock()
		jb.abort = nil
		w.mu.Unlock()
		cancel()
	}, nil
}

// fetchInputs fetches jb's inputs into dir and returns their names: each at most worker.media.max_bytes, all of them
// together at most worker.caps.max_disk_bytes (the size of the job's /tmp they are copied to), each matching its
// pinned sha256.
//
// With worker.media on, each input is read with its token, and one its app may not read (another app's object) is
// read from Media's public address instead (v0.83): that answers only for a public or unlisted object. With it off,
// every input comes from the public address. A misconfigured worker.media (no token) still fails the job: it never
// quietly reads without the credential the operator set up.
func (w *Worker) fetchInputs(jb *job, dir string) ([]string, error) {
	if len(jb.req.Inputs) == 0 {
		return nil, nil
	}
	deadline := jb.received.Add(jb.ttl)
	var own, pub *mediaClient
	var err error
	if w.cfg.Media.Enabled {
		if own, err = newMediaClient(w.cfg.Media, w.mediaRT, deadline); err != nil {
			return nil, err
		}
	}
	if !w.cfg.Media.NoPublicInputs {
		if pub, err = newPublicMediaClient(w.cfg.Media, w.mediaRT, deadline); err != nil {
			return nil, err
		}
	}
	if own == nil && pub == nil {
		return nil, errors.New("worker.media is off")
	}
	ctx, done, err := w.jobContext(jb)
	if err != nil {
		return nil, err
	}
	defer done()
	left := w.caps.MaxDiskBytes
	names := make([]string, 0, len(jb.req.Inputs))
	for _, in := range jb.req.Inputs {
		var n int64
		if own != nil {
			n, err = own.fetchInput(ctx, in, dir, min(own.cfg.MaxBytes, left))
			if err != nil && pub != nil && unreadable(err) {
				n, err = pub.fetchInput(ctx, in, dir, min(pub.cfg.MaxBytes, left))
			}
		} else {
			n, err = pub.fetchInput(ctx, in, dir, min(pub.cfg.MaxBytes, left))
		}
		if err != nil {
			return nil, err
		}
		left -= n
		names = append(names, in.Name)
	}
	return names, nil
}

// storeResult is the job_exit result for r, a function's valid JSON result: r itself up to resultBytes, beyond that
// {"media_id": …} of the Media object it is uploaded as (only read past resultBytes with worker.media on).
func (w *Worker) storeResult(jb *job, r []byte) (json.RawMessage, error) {
	if len(r) <= resultBytes {
		return json.RawMessage(r), nil
	}
	c, ctx, done, err := w.mediaClient(jb)
	if err != nil {
		return nil, err
	}
	defer done()
	id, err := c.uploadResult(ctx, jb.req.ID, r)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]string{"media_id": id})
}

// othersEnv is all of a function's own env that another person's job, or a job relayed from another machine, gets
// (Link v0.65): settings, never the owner's keys. The installer writes the owner's API keys and GitHub token into the
// Codes runner's env (DEEPSEEK_API_KEY, ANTHROPIC_API_KEY, OPENAI_API_KEY, GITHUB_TOKEN); such a job brings its own.
var othersEnv = map[string]bool{"HOME": true, "PATH": true, "LANG": true, "LC_ALL": true, "TZ": true, "TMPDIR": true,
	"GOMAXPROCS": true, "OPENVIBE_CODES_HOME": true, "OPENVIBE_CODES_ACT_BIN": true}

// jobEnv is the whole environment of a job: nothing is inherited from the Link (no credential, no secrets), only a
// fixed PATH, the working directory as HOME and TMPDIR, the job id, and the function's own env from the config: all
// of it for the owner's own job, only othersEnv for anyone else's.
func jobEnv(fn config.FunctionConfig, dir, id string, origin Origin) []string {
	env := map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": dir, "TMPDIR": dir, "LANG": "C.UTF-8",
		"OPENVIBE_JOB_ID": id}
	for k, v := range fn.Env {
		if origin == OriginOwner || othersEnv[k] {
			env[k] = v
		}
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func ms(v int64) time.Duration { return time.Duration(v) * time.Millisecond }
