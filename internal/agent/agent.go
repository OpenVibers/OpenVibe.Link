// Package node ties the Agent together: the control link, the plugins, the safety rules, video and the local control
// socket. Every path that should stop the motors ends in Manager.StopAll or EstopAll:
//
//	link lost (disconnect, deadman)       → StopAll
//	server estop                          → latch (persisted) → EstopAll
//	`openvibe-link stop` (socket or file) → latch (persisted) → EstopAll
//	core shutdown                         → StopAll, then each plugin's stdin is closed (plugins stop on EOF)
//	plugin crash                          → restarted stopped, estop re-sent if latched
//	core dies without cleanup             → plugins stop on EOF or after 1 s without a heartbeat
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	linkanalytics "github.com/OpenVibers/OpenVibe.Link/internal/analytics"
	"github.com/OpenVibers/OpenVibe.Link/internal/codesrunner"
	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/connect"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/egress"
	"github.com/OpenVibers/OpenVibe.Link/internal/firstrun"
	"github.com/OpenVibers/OpenVibe.Link/internal/fleet"
	"github.com/OpenVibers/OpenVibe.Link/internal/link"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/mono"
	"github.com/OpenVibers/OpenVibe.Link/internal/panel"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
	"github.com/OpenVibers/OpenVibe.Link/internal/send"
	"github.com/OpenVibers/OpenVibe.Link/internal/specs"
	"github.com/OpenVibers/OpenVibe.Link/internal/stream"
	"github.com/OpenVibers/OpenVibe.Link/internal/video"
	"github.com/OpenVibers/OpenVibe.Link/internal/worker"
)

// Options configure a Agent.
type Options struct {
	Config  *config.Config
	Paths   config.Paths
	Creds   *credentials.Credentials
	Log     *slog.Logger
	Version string

	// Tokens are a Network-paired machine's node tokens; nil builds them from Creds.
	Tokens link.Tokens

	// CanQuit lets `openvibe-link quit` end the process: true when it runs from a terminal or a sign-in start, false
	// under a service manager, which would only start it again.
	CanQuit bool

	// NoShares keeps saved Connect shares down (the guided dry run, which must not open a tunnel).
	NoShares bool

	// For tests.
	ReauthInterval    time.Duration
	HeartbeatInterval time.Duration
	LinkBackoffMin    time.Duration
	VideoLoopback     bool
	LatchPoll         time.Duration
	// CodesAgents replaces the probe of this machine's coding-agent CLIs (for tests).
	CodesAgents func() []panel.CodesAgent
	// FileSendRelay replaces this machine's Link Send client for fs send (for tests).
	FileSendRelay FileSendRelay
}

// Agent is a running device agent.
type Agent struct {
	opt       Options
	mic       *video.MicSource // the camera stream's microphone (video.audio), or nil
	log       *slog.Logger
	analytics *linkanalytics.Reporter
	latch     *safety.Latch
	dedup     *safety.Dedup
	jobs      *jobs
	// worker runs function jobs; nil unless config.worker is enabled on Linux and its boot-time probe passed.
	worker *worker.Worker
	// fleet is what this machine's coding agents have left (Codes C9c): the Codes runner's own logins probe, sent
	// with every heartbeat. Nil when the machine has no OpenVibe.Codes runner declared.
	fleet *fleet.Prober
	// codesRunner keeps the worker's OpenVibe.Codes runner at the current release (v0.76.0); nil when it is not ours to move.
	codesRunner *codesrunner.Updater
	// machine is what the machine is (internal/specs), read off the start path and every half hour; nil until then.
	machineMu sync.Mutex
	machine   *specs.Machine
	mgr       *plugins.Manager
	link      *link.Link
	pub       *video.Publisher
	// camWHIP and camKey are the camera's WHIP session; camNative is ov-desk publishing a camera command's H.264 itself
	// (v0.78), when it runs: the status reads it instead of pub.
	camWHIP   string
	camKey    credentials.Secret
	camNative atomic.Pointer[video.NativePublisher]
	// browsing is what this Agent's own browsing exit carried (plan 386); nil until startPanel offers its connection.
	browsing atomic.Pointer[egress.Activity]
	// screen is the owner's live view of the machine's screen (screen.go), apart from a robot's camera.
	screen screenState
	// deskStream is the agent's desk stream (stream.go, Agent Streams S1); one at a time.
	deskMu      sync.Mutex
	deskStream  *stream.Agent
	deskCapture deskCaptureID
	deskStarts  map[deskCaptureID]*deskStreamStart
	// liveTokens buys node tokens for openvibe.live (Agent Streams S1). Nil unless this machine is Network-paired.
	// chatTokens buys node tokens for openvibe.chat (Agent Streams S4): the desk asks Chat for the sound of a
	// line, with the person's own token.
	chatTokens *link.TokenSource
	liveTokens *link.TokenSource

	ctx context.Context
	// quit ends Run on `openvibe-link quit` (control), and quitting tells Run to answer ErrQuit.
	quit     context.CancelFunc
	quitting atomic.Bool

	mu          sync.Mutex
	partyID     string
	partyCancel context.CancelFunc
	partyDone   chan struct{}
	limits      safety.Limits
	// haltEpochs: per robot, the newest turn_epoch a halt carried (noteHaltEpoch); older commands are refused.
	haltEpochs map[string]int64
	allowed    map[string]bool
	telemetry  map[string]map[string]any // per plugin, latest
	// telemDown: plugins whose process is not running now (starting, down, stopped). Their last frame is kept for local
	// checks (computerLevel) but is no longer sent or shown: it was measured by a process that is gone (AW-03).
	// telemClear: how many more empty frames to send so Bot replaces the frame it holds when nothing else is left.
	telemDown  map[string]bool
	telemClear int
	events     []protocol.Event
	// Vibe by voice (contracts 0.214.0): the owner's setting from Bot's config, and which plugin asked each voice_ask
	// still waiting for its answer.
	voiceStatusKnown bool // a voice setting from this connection, for local status only
	voiceOn          bool
	callWord         string
	voiceAskedBy     map[string]string
	// roles are what the machine does for the network, as the owner set them on the hub (plan L34): the ids of the
	// catalogue (codes.worker, desks.host, ai.host, bot.robot). They arrive in the config frame at check-in.
	roles     []string
	telemMS   int
	jpeg      *video.JPEGSource
	jpegFrom  string
	videoSrc  string
	lastTelem time.Time
	started   time.Time

	// configured is set by the first config on a connection; until then only halt runs, so a latch the owner set
	// while the link was down is applied before any motion.
	configured bool

	robotIDs []string // the robots this device serves, from the connection's hello
	session  string   // the connection's session id, from its hello: each command's provenance

	// approvals waiting on the machine (the computer plugin at level "ask"), by command id: what
	// `openvibe-link approvals` lists and `approve`/`deny` answer.
	approvals map[string]Approval
	// input commands in flight, by id, and when the last one finished: `approve` is refused while the agent drives
	// the mouse or keyboard and for InputGuard after, so an approved click cannot press another request's Approve.
	inputs     map[string]bool
	inputEnded time.Time
	// fileSendStops ends each fs send upload in flight the moment a stop is latched (onLatch), not on a later poll.
	fileSendStops map[*fileSendStop]bool
	// restreamTests ends the panel's upload test in flight the moment a stop is latched (onLatch).
	restreamTests map[*context.CancelCauseFunc]bool
	// headlightAt: the last accepted headlight instants on this machine (at most HeadlightPerSecond), for the shared
	// 2 requests/second budget. It is one budget for Bot's commands and the owner's local controls.
	headlightAt []mono.Instant
	trayToldAt  time.Time // when the computer plugin was last told the tray shows its approvals

	// panel is Link's own window (nil until Run started it). panelOff are the capability switches turned off in it and
	// panelFirst is its first-run answer, both kept in state/panel.json; activity is what "What happened here" lists,
	// newest first.
	panel           *panel.Server
	panelOff        map[string]bool
	panelFirst      *panelFirstRun
	panelClipboard  bool
	panelAutoAccept bool
	activity        []activityLine
	// receiptSeq numbers accepted assignment receipts, one number per acceptance; receiptMu makes accepting a job and
	// writing its receipt one step against a receipt's Stop, so that Stop never reaches a later job holding the same id.
	receiptSeq uint64
	receiptMu  sync.Mutex
	// codes is what the Codes worker ran here today; codesAgents caches the coding-agent CLIs the window shows.
	codes       *codesTaskState
	codesAgents codesAgentsCache
	// shares keeps OpenVibe Connect shares up and lets the window add or end one.
	shares *shareSet
	// accessInbox keeps received agent tasks until answered or 24 hours old.
	accessInbox   *access.Inbox
	grantVerifier *access.Verifier
	accessClient  *access.Client
	accessLook    sync.Mutex // one look at the machine-access requests at a time (refreshAccessRequests)
	localAgents   map[string]localAgent
	relayWaiting  map[string]chan relayReply
	relayOpening  map[string]chan relayOpened
	relaySessions map[string]*machineRelay
	relaySources  map[string]relaySource
	agentResults  map[string]chan string
	remoteJobs    map[string]string
	grantedSend   *send.LAN
}

// ErrQuit is what Run returns after `openvibe-link quit`: every actuator stopped, nothing latched, the process may exit.
var ErrQuit = errors.New("quit by its owner")

// The command answer cache (dedup): every command's answer, its data included, is kept in memory so a resent id gets
// the same answer and never runs twice. An answer older than commandAnswerTTL, or past the newest commandAnswersKept,
// is dropped when the next command arrives, unless its command's own deadline is still ahead (it is kept until then).
// A dropped answer leaves its id alone in the newest commandAnswersKept*safety.ForgottenPerAnswer forgotten ids, so
// the same id is answered as already handled, its outcome unknown, and is not run again.
const (
	commandAnswersKept = 4096
	commandAnswerTTL   = 10 * time.Minute
)

// InputGuard is how long after an input command `approve` stays refused.
const InputGuard = 2 * time.Second

// deadlineSlack is how long past a command's deadline_ms its id is still remembered: a repeat of it on a new
// connection is judged on that connection's fresh estimate of Bot's clock, which may trail the old one.
const deadlineSlack = 10 * time.Second

// Headlights (Maticus's 2026-11-11 handoff, docs/hardware-looi.md): Bot mints a headlight with an original 300 ms
// lifetime and a deadline of at most 250 ms; by the time it reaches this machine at least 50 ms of that original
// lifetime must be left (0.62.0; it was 200 until Maticus, 11-12: P7's tray accepts a headlight with 50 ms or more, and
// the stricter floor here refused ones the tray would have taken).
// At most two are accepted in any rolling second, shared by every source (Bot and the owner's local controls).
const (
	HeadlightLifetimeMS = 300
	HeadlightDeadlineMS = 250
	HeadlightReserveMS  = 50
	HeadlightPerSecond  = 2
)

// trayTTL is how long the computer plugin trusts one "the tray shows your approvals"; the tray says it again
// every poll and the core passes it on at most every trayRetell.
const (
	trayTTL    = 15
	trayRetell = 5 * time.Second
)

// Approval is one computer command waiting for its owner's answer on the machine.
type Approval struct {
	ID        string `json:"id"` // local approval nonce
	CommandID string `json:"command_id"`
	binding   *plugins.ApprovalRequest
	Plugin    string `json:"plugin"`
	Kind      string `json:"kind,omitempty"`
	Title     string `json:"title,omitempty"`
	Summary   string `json:"summary,omitempty"`
	At        int64  `json:"at"`
	ExpiresS  int64  `json:"expires_s,omitempty"`
	// Copilot: a step the agent proposes (accept runs it, deny skips it, which the agent is told is no error);
	// Editable: its text may be changed with `openvibe-link edit` (a typing step). Both from the plugin's own event.
	Copilot  bool `json:"copilot,omitempty"`
	Editable bool `json:"editable,omitempty"`
	// Private: the summary carries a shell line's detail (a decoded command, a stdin script). It is shown only where
	// the owner reads and answers it (the tray's menu, `openvibe-link approvals`), never in a desktop notice, the
	// panel's activity or its running list.
	Private bool `json:"private,omitempty"`
}

// privateApprovalText is what a general surface says of a private approval instead of its summary.
const privateApprovalText = "a shell line (read it in the tray's menu or with openvibe-link approvals)"

// publicText is what a general surface (activity, the panel's running list) may say of an approval: its summary, or
// for a private one only that it is a shell line.
func (a Approval) publicText() string {
	if a.Private {
		return privateApprovalText
	}
	return strings.TrimSpace(a.Summary)
}

// New builds a Agent. Run starts it.
func New(opt Options) (*Agent, error) {
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	if opt.LatchPoll == 0 {
		opt.LatchPoll = 250 * time.Millisecond
	}
	latch, err := safety.OpenLatch(opt.Paths.LatchFile())
	if err != nil {
		opt.Log.Error("latch", "err", err)
	}
	var reporter *linkanalytics.Reporter
	if opt.Config != nil && opt.Config.Analytics.Enabled {
		reporter, err = linkanalytics.NewReporter(opt.Config.Analytics, os.Getenv, opt.Log)
		if err != nil {
			opt.Log.Warn("analytics off: invalid configuration", "err", err)
		}
	}
	panelOff, panelFirst := loadPanel(opt.Paths.StateDir, opt.Creds != nil)
	panelClipboard, panelAutoAccept := loadPanelSettings(opt.Paths.StateDir)
	n := &Agent{opt: opt, log: opt.Log, analytics: reporter, latch: latch, dedup: safety.NewDedup(commandAnswersKept, commandAnswerTTL),
		jobs: newJobs(nil), telemetry: map[string]map[string]any{}, telemMS: 500, approvals: map[string]Approval{}, inputs: map[string]bool{},
		panelOff: panelOff, panelFirst: panelFirst, panelClipboard: panelClipboard, panelAutoAccept: panelAutoAccept, localAgents: loadLocalAgents(opt.Paths.StateDir), relayWaiting: map[string]chan relayReply{}, relayOpening: map[string]chan relayOpened{}, relaySessions: map[string]*machineRelay{}, relaySources: map[string]relaySource{}, agentResults: map[string]chan string{}, remoteJobs: map[string]string{}}
	home, _ := os.UserHomeDir()
	n.codes = loadCodesTasks(opt.Paths.StateDir, home, opt.Log)
	n.codesAgents.fn = opt.CodesAgents
	n.accessInbox, err = access.OpenInbox(opt.Paths.StateDir + string(os.PathSeparator) + "agent-inbox.json")
	if err != nil {
		return nil, err
	}
	if opt.Creds != nil && opt.Creds.NetworkPaired() {
		n.grantVerifier = access.NewVerifier(opt.Creds.Network, opt.Creds.Principal)
		n.accessClient = &access.Client{Origin: opt.Creds.Network, Tokens: link.NewTokenSourceFor(opt.Creds, nil, "openvibe-link/"+opt.Version, "openvibe.network")}
	}
	n.limits = safety.Merge(protocol.Limits{}, opt.Config.Limits.MaxSpeed, opt.Config.Limits.MaxTurn, opt.Config.Limits.MaxCommandMS)

	var specs []plugins.Spec
	exe, _ := os.Executable()
	for _, p := range opt.Config.Plugins {
		if p.Disabled {
			continue
		}
		var env []string
		for k, v := range p.Env {
			env = append(env, k+"="+v)
		}
		sort.Strings(env)
		env = append(env, config.EnvStateDir+"="+opt.Paths.StateDir, config.EnvConfigDir+"="+opt.Paths.ConfigDir)
		if exe != "" {
			env = append(env, "OPENVIBE_LINK_EXE="+exe) // `openvibe-link desk-sandbox` for the computer plugin's shared desks
		}
		cfg := map[string]any{}
		for k, v := range p.Config {
			cfg[k] = v
		}
		if _, ok := cfg["frame_dir"]; !ok {
			cfg["frame_dir"] = opt.Paths.FramesDir() + string(os.PathSeparator) + p.Name
		}
		specs = append(specs, plugins.Spec{Name: p.Name, Argv: opt.Config.PluginCommand(p, opt.Paths), Env: env, Dir: p.Dir, Config: cfg, StrictTiming: p.StrictTiming})
	}
	n.mgr = plugins.NewManager(specs, opt.Log)
	// Upgrade a pre-existing remote stop to the computer's local-resume policy.
	if st := latch.State(); st.Remote && n.hasComputer() && !st.Computer {
		if _, err := latch.SetRemoteWithComputer(st.RemoteReason, true); err != nil {
			n.log.Error("could not persist computer stop", "err", err)
		}
	}

	// Codes C9c: the same Codes runner the worker runs, asked for its logins instead of a job. The probe runs as the
	// Agent's user, the home worker.plan_logins names are under, and only its answer (labels, numbers, times) leaves.
	if cmd := codesProbeCommand(opt.Config.Worker.Functions); cmd != nil {
		fo := fleet.Options{Command: cmd, Log: opt.Log}
		// The person's own sign-ins live in their sandbox when the Codes entry keeps one (12-10, plan 8.9): the probe
		// reads the machine owner's sandbox, as the jobs' user, the way a job there sees it (runner 0.20.0 reads
		// OPENVIBE_SANDBOX). Only a sandbox that exists: the probe never makes one.
		if dir := ownerSandbox(opt.Config.Worker, opt.Paths.StateDir); dir != "" {
			fo.Env = []string{"OPENVIBE_SANDBOX=" + dir}
			fo.Prepare = asJobsUser(opt.Config.Worker.RunAs)
		}
		n.fleet = fleet.New(fo)
	}
	// v0.76.0: the same entry's runner, kept at the release openvibe.codes names (the owner, 11-17: Link does it, nobody
	// logs in). Only the installer's shape, only where this Link can write beside it, and never mid-job.
	n.codesRunner = n.newCodesRunner(opt.Config.Worker.Functions)
	if opt.Creds != nil {
		u := opt.Creds.DeviceURL
		if u == "" {
			server := opt.Creds.Server
			if server == "" {
				server = opt.Config.Server
			}
			if u, err = link.DeviceURL(server); err != nil {
				return nil, err
			}
		}
		lo := link.Options{URL: u, Credential: opt.Creds.Credential, UserAgent: "openvibe-link/" + opt.Version,
			Log: opt.Log, HeartbeatInterval: opt.HeartbeatInterval, BackoffMin: opt.LinkBackoffMin, ReauthInterval: opt.ReauthInterval}
		if n.fleet != nil {
			lo.Fleet = n.fleet.Latest
		}
		if opt.Creds.NetworkPaired() {
			// A Network-paired machine authenticates with node tokens, never a Bot credential.
			lo.Credential = credentials.Secret{}
			if opt.Tokens != nil {
				lo.Tokens = opt.Tokens
			} else {
				lo.Tokens = link.NewTokenSource(opt.Creds, nil, lo.UserAgent)
			}
		}
		n.link = link.New(lo, n)
		if opt.Creds.NetworkPaired() {
			// Agent Streams S1: a Agent principal acting for its owner calls openvibe.live. Network grants it
			// live.agent-stream.publish for its owner.
			n.liveTokens = link.NewTokenSourceFor(opt.Creds, nil, lo.UserAgent, "openvibe.live")
			// S4: the desk's voice is the person's own, so the token names them.
			n.chatTokens = link.NewTokenSourceFor(opt.Creds, nil, lo.UserAgent, "openvibe.chat")
		}
		// The WHIP endpoint is the pairing's whip_url (built by Bot from the publish key) unless the config sets one.
		whip := opt.Config.Video.WHIPURL
		if whip == "" {
			whip = opt.Creds.WHIPURL
		}
		if whip == "" && opt.Config.Video.Source != "off" {
			opt.Log.Info("video off: no video.whip_url in the config")
		}
		if whip != "" && opt.Config.Video.Source != "off" {
			// A microphone (video.audio) puts the room's sound on the robot's stream (2026-12-02). The audio track is
			// on whenever the setting is, so a microphone plugged in later is heard without a restart.
			micOn := opt.Config.Video.Audio != "" && opt.Config.Video.Audio != "off" && opt.Config.Video.Audio != "none"
			n.pub = video.NewPublisher(video.Options{WHIPURL: whip, PublishKey: opt.Creds.PublishKey,
				ICEServers: opt.Creds.ICEServers, Log: opt.Log, IncludeLoopback: opt.VideoLoopback, Audio: micOn})
			n.camWHIP, n.camKey = whip, opt.Creds.PublishKey
			if micOn {
				n.mic = video.NewMicSourceFor(opt.Config.Video.Audio, opt.Config.Video.FFmpeg, opt.Log)
				n.pub.SetMicFrames(n.mic.Frames())
			}
		}
	}
	if opt.Config.Worker.Enabled {
		// The worker starts when the local configuration has it; the hub's role codes.worker asks for it again at
		// check-in (startWorker), which never turns on what the local configuration turned off.
		n.startWorker("the local configuration")
	}
	n.latch.OnChange(n.onLatch)
	return n, nil
}

// Run runs until ctx ends, then stops every actuator and waits for the plugins to exit. It ends on its own, with
// link.ErrLinkRevoked, when OpenVibe.Network refuses the machine's node credential.
func (n *Agent) Run(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var fatal error
	n.ctx = ctx
	n.quit = cancel
	n.started = time.Now()
	ctlErr := make(chan error, 1)
	go func() { ctlErr <- localctl.Serve(ctx, n.opt.Paths.SocketPath(), n.control) }()
	select {
	case err := <-ctlErr:
		if err != nil {
			return err
		}
	case <-time.After(50 * time.Millisecond):
	}

	pctx, cancelPlugins := context.WithCancel(context.Background())
	// A stop latched on disk is set on every plugin before any starts: each process's first lines are then hello and
	// the stop replayed (cause latched, first_cause what set it), before it can be routed any command.
	if st := n.latch.State(); st.Stopped() || st.Computer {
		n.log.Warn("starting with the stop latched", "remote", st.Remote, "local", st.Local, "computer", st.Computer)
	}
	n.applyPluginLatch(n.latch.State(), false)

	// Link's own window, and the Connect shares it can add or end, start with the Agent.
	n.shares = newShareSet(ctx, n.opt.Paths.ConfigDir, n.shareOptions())
	if !n.opt.NoShares {
		n.shares.StartAll()
	}
	n.startPanel(ctx)

	// What the machine is: read away from the start (lspci, nvidia-smi or system_profiler can take seconds), sent with
	// the next status, read again every half hour (the free disk moves).
	go n.readMachine(ctx)

	n.mgr.Start(pctx)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); n.pump(ctx) }()
	go func() { defer wg.Done(); n.pollLatch(ctx) }()
	go func() { defer wg.Done(); n.startVideo(ctx) }()
	if n.fleet != nil {
		wg.Add(1)
		go func() { defer wg.Done(); n.fleet.Run(ctx) }()
	}
	if n.codesRunner != nil {
		wg.Add(1)
		go func() { defer wg.Done(); n.codesRunner.Run(ctx) }()
	}
	if n.accessClient != nil {
		wg.Add(1)
		go func() { defer wg.Done(); n.pollAccessRequests(ctx) }()
		if n.opt.Config.AgentsTalk {
			wg.Add(1)
			go func() { defer wg.Done(); n.registerLocalAgents(ctx) }()
		}
	}
	// OpenVibe's own computer pool (docs/party-desktop.md): a machine the owner registered asks Chat what to host.
	if n.opt.Config.PartyPool.Enabled {
		wg.Add(1)
		go func() { defer wg.Done(); n.pollPartyPool(ctx) }()
	}
	if n.link != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := n.link.Run(ctx); err != nil {
				fatal = err
				cancel()
			}
		}()
	} else {
		n.log.Warn("not paired: running local only (run `openvibe-link pair <CODE>`)")
	}
	<-ctx.Done()
	n.mu.Lock()
	partyDone := n.partyDone
	n.mu.Unlock()
	if partyDone != nil {
		select {
		case <-partyDone:
		case <-time.After(55 * time.Second):
			n.log.Warn("party desktop cleanup timed out")
		}
	}
	n.log.Info("shutting down: stopping every actuator")
	n.stopDeskStream(false)
	n.mgr.StopAll(plugins.StopShutdown)
	if n.worker != nil {
		n.worker.Close()
	}
	cancelPlugins()
	n.mgr.Wait()
	wg.Wait()
	if fatal == nil && n.quitting.Load() {
		return ErrQuit
	}
	return fatal
}

// ---- link.Handler ----

// Connected sends nothing: Bot sends config right after hello, and the first status and estop_state go out once it
// has been applied (applyConfig), so they report the latch the owner may have set while the link was down.
func (n *Agent) Connected() {
	n.mu.Lock()
	n.configured, n.robotIDs, n.session = false, nil, ""
	n.voiceStatusKnown = false
	n.mu.Unlock()
}

func (n *Agent) Disconnected(err error) {
	// Bot closing with 1012 is a planned restart (a deploy): the stop says so, so a driver can stop its motors without
	// latching a stop of its own that the owner would then have to clear by hand (Maticus, 11-12).
	if errors.Is(err, link.ErrServerRestart) {
		n.log.Warn("link closed for a server restart: stopping every actuator", "err", err)
		n.mgr.StopAll(plugins.StopLinkRestart)
	} else {
		n.log.Warn("link lost: stopping every actuator", "err", err)
		n.mgr.StopAll(plugins.StopLinkLost)
	}
	n.mu.Lock()
	n.configured = false
	n.voiceStatusKnown = false
	n.mu.Unlock()
}

func (n *Agent) Frame(f protocol.Frame) {
	switch m := f.Msg.(type) {
	case protocol.Hello:
		n.mu.Lock()
		n.robotIDs, n.session = m.RobotIDs, m.SessionID
		n.mu.Unlock()
		n.log.Info("server hello", "device", m.DeviceID, "robots", m.RobotIDs, "session", m.SessionID)
	case protocol.Config:
		n.applyConfig(m)
	case protocol.Command:
		n.command(m, f.TS, f.Seq, mono.Now())
	case protocol.Estop:
		// latched:false is the owner's clear. It clears only the remote latch: a local (CLI or file) stop stays.
		if m.Latched {
			n.remoteEstop("by "+m.By, m.By)
		} else {
			n.remoteClear(m.By)
		}
		n.sendEstopState()
	case protocol.JobRequest:
		n.job(m)
	case protocol.JobCancel:
		n.jobCancel(m)
	case protocol.JobStdin:
		n.jobStdin(m)
	case protocol.VoiceAnswer:
		n.voiceAnswer(m)
	case protocol.JobExitAck:
		if n.worker != nil {
			n.worker.ExitAck(m.ID)
		} else {
			n.log.Debug("job_exit_ack ignored: no worker", "id", m.ID)
		}
	case protocol.AgentTaskFrame:
		if err := n.receiveAgentTask(m); err != nil {
			n.log.Warn("agent task refused", "err", err)
		}
	case protocol.AgentTaskResultAck:
		n.agentResultAck(m.TaskID, "")
	case protocol.AccessRevoked:
		n.revokeAccess(m)
	case protocol.RelayOpened:
		// Store the session before the next frame is read: relay.frame may follow
		// on the same socket, and its goroutine must find the session.
		n.receiveRelayOpened(m)
	case protocol.RelayFrame:
		go n.receiveRelayFrame(m)
	case protocol.RelayClosed:
		n.receiveRelayClosed(m)
	case protocol.Error:
		if strings.HasPrefix(m.Code, "bot.relay_") || strings.HasPrefix(m.Code, "bot.agent_task_") {
			n.failRelayWaiters(m.Code + ": " + m.Detail)
		}
		if strings.HasPrefix(m.Code, "bot.agent_task_") {
			n.failAgentResults(m.Code + ": " + m.Detail)
		}
	}
}

func (n *Agent) remoteEstop(reason, by string) {
	n.log.Warn("stop from the server", "by", by)
	n.mgr.EstopAll(plugins.EstopRemote, safety.CleanReason(reason)) // at once, before the disk write
	if _, err := n.latch.SetRemoteWithComputer(reason, n.hasComputer()); err != nil {
		n.log.Error("could not persist the stop (it is held in memory)", "err", err)
	}
}

func (n *Agent) remoteClear(by string) {
	n.log.Warn("stop cleared by the server", "by", by)
	if _, err := n.latch.ClearRemote(); err != nil {
		n.log.Error("could not persist the stop clear", "err", err)
	}
}

func (n *Agent) applyConfig(c protocol.Config) {
	// The server's estop_latched is the owner's latch: it may have been set or cleared while the link was down.
	if st := n.latch.State(); c.EstopLatched && !st.Remote {
		n.remoteEstop("latched on the server", "server")
	} else if !c.EstopLatched && st.Remote {
		n.remoteClear("server")
	}
	l := safety.Merge(c.Limits, n.opt.Config.Limits.MaxSpeed, n.opt.Config.Limits.MaxTurn, n.opt.Config.Limits.MaxCommandMS)
	n.mu.Lock()
	n.limits = l
	n.allowed = nil
	if c.AllowedCommands != nil {
		n.allowed = map[string]bool{protocol.KindHalt: true}
		for _, k := range c.AllowedCommands {
			n.allowed[k] = true
		}
	}
	first := !n.configured
	// The roles change with the flag that says they are this connection's: the window never shows the last
	// connection's roles as current while the first status and the stop state go out.
	n.configured = true
	n.roles = append([]string(nil), c.Roles...)
	n.mu.Unlock()
	if first {
		n.sendStatus()
		if n.worker != nil {
			n.worker.Resend()
		}
	}
	n.sendEstopState()
	if n.link != nil {
		hb := c.HeartbeatMS
		if hb <= 0 {
			hb = c.Limits.HeartbeatMS
		}
		n.link.SetTiming(hb)
	}
	n.log.Info("config", "max_speed", l.MaxSpeed, "max_turn", l.MaxTurn, "max_command_ms", l.MaxCommandMS,
		"allowed", c.AllowedCommands, "estop_latched", c.EstopLatched)
	n.mu.Lock()
	n.voiceOn, n.callWord = c.Voice, c.CallWord
	n.voiceStatusKnown = true
	n.mu.Unlock()
	n.tellVoice(nil)
	n.applyRoles(c.Roles)
}

// The machine roles of the network's hub (plan L34; Contracts 0.257.0 network.machine-roles@1): what the machine does
// for the network, as the owner set them. The catalogue is the products' own (each declares the roles it installs).
const (
	RoleCodesWorker = "codes.worker" // the Codes job runner: this machine runs its owner's coding jobs
	RoleDesksHost   = "desks.host"   // the desk sandbox: this machine hosts desks for agents
	RoleAIHost      = "ai.host"      // the local model server, as OpenVibe Link's ai plugin
	RoleBotRobot    = "bot.robot"    // the robot drivers the profile asks for
)

// applyRoles turns on the features the roles name that this machine has.
//
// The local configuration always wins (ADR-045): a role never installs anything, never starts a plugin the machine
// was not installed for, and never turns on a feature the owner turned off here. What it does is start what the
// machine was installed for and has not started yet (the job worker), and say plainly which role it could not
// honour, so the owner sees it on the machine as well as on the hub.
func (n *Agent) applyRoles(roles []string) {
	if len(roles) == 0 {
		return
	}
	for _, role := range roles {
		switch role {
		case RoleCodesWorker:
			if n.startWorker("the role codes.worker") {
				n.log.Info("role applied: the job worker runs", "role", role)
			}
		case RoleDesksHost:
			if n.hasDeskHost() {
				n.log.Info("role applied: this machine hosts desks", "role", role)
			} else {
				n.log.Info("role not applied: this machine has no desk host installed", "role", role)
			}
		case RoleAIHost:
			if n.hasAIHost() {
				n.log.Info("role applied: this machine serves its own models", "role", role)
			} else {
				n.log.Info("role not applied: this machine has no model server installed", "role", role)
			}
		case RoleBotRobot:
			// The robot drivers are the machine's own job: the profile asked for them at install time.
			n.log.Info("role applied: this machine drives its robot", "role", role)
		default:
			n.log.Info("role not known here: ignored", "role", role)
		}
	}
}

// startWorker starts the job worker when the local configuration has it and it is not running yet. It is the work the
// boot does; the role codes.worker asks for it again at check-in, so a machine whose worker was configured but not
// running starts it. → whether it is running afterwards.
func (n *Agent) startWorker(why string) bool {
	n.mu.Lock()
	running := n.worker != nil
	n.mu.Unlock()
	if running {
		return true
	}
	if !n.opt.Config.Worker.Enabled {
		n.log.Info("worker off: the local configuration has it off, and the local configuration wins", "why", why)
		return false
	}
	wcfg := n.opt.Config.Worker
	// No job may see the Agent's config, credential, state or control socket (they all lie in these).
	wcfg.LinkDirs = []string{n.opt.Paths.ConfigDir, n.opt.Paths.StateDir}
	// The people's persistent sandboxes: beside the state directory, never in it (no job may see the Link's state).
	wcfg.SandboxesDir = sandboxesDir(wcfg, n.opt.Paths.StateDir)
	// What the worker keeps of each job from Bot until its job_exit is acked, so a restart still reports it.
	if n.opt.Paths.StateDir != "" {
		wcfg.JobsDir = filepath.Join(n.opt.Paths.StateDir, "worker-jobs")
	}
	w := worker.New(wcfg, n.sendJobFrame, n.log)
	if err := w.Probe(); err != nil {
		n.log.Error("worker off: jobs cannot run isolated here, every job is refused", "err", err)
		return false
	}
	n.mu.Lock()
	n.worker = w
	configured := n.configured
	n.mu.Unlock()
	w.SetStopped(stopFault(n.latch.State()))
	n.jobs.admit = w.AdmitFrom
	// Advertise a class only when an entry implements it, and only here, after the sandbox probe passed.
	n.jobs.classes = w.Classes()
	n.log.Info("worker on", "functions", len(wcfg.Functions), "why", why)
	// Started after the link was configured (the role codes.worker): the job_exits kept from before a restart go out
	// now, not only at the next reconnect.
	if configured {
		w.Resend()
	}
	return true
}

// hasDeskHost says whether this machine was installed as a desk host: the computer plugin with desks of its own.
// The installer writes them as allow_desk (with desk_dir, max_desks …) on the plugin's config; an older layout nested
// them under desk. Either one is a desk host (2026-11-12: ov-node-01, a shared desk host, said it had none).
func (n *Agent) hasDeskHost() bool {
	for _, p := range n.opt.Config.Plugins {
		if p.Name != "computer" && p.Name != "computer.py" {
			continue
		}
		if on, ok := p.Config["allow_desk"].(bool); ok && on {
			return true
		}
		if d, ok := p.Config["desk"].(map[string]any); ok && len(d) > 0 {
			return true
		}
	}
	return false
}

// sharesDesks says whether this machine is a shared desk host: its desks serve other people, each in a sandbox (the
// installer's --desk-host --shared writes desk_isolation "sandbox"). It is OpenVibe's machine, or one lent or rented
// to serve others, never someone's home internet.
func (n *Agent) sharesDesks() bool {
	for _, p := range n.opt.Config.Plugins {
		if p.Name != "computer" && p.Name != "computer.py" {
			continue
		}
		if iso, _ := p.Config["desk_isolation"].(string); iso == "sandbox" {
			return true
		}
	}
	return false
}

// hasAIHost says whether this machine was installed with the ai plugin (the local model server).
func (n *Agent) hasAIHost() bool {
	for _, p := range n.opt.Config.Plugins {
		if p.Name == "ai" || p.Name == "ai.py" {
			return true
		}
	}
	return false
}

// voiceAllowed is whether Vibe may hear this machine now: the owner's switch is on and no stop is latched (the local
// `openvibe-link stop` or the owner's remote one). It is asked again right before a question leaves and before an
// answer is spoken, so a switch turned off or a stop pressed while a question waited is never overtaken.
func (n *Agent) voiceAllowed() bool {
	n.mu.Lock()
	on := n.voiceOn
	n.mu.Unlock()
	return on && !n.latch.State().Stopped()
}

// tellVoice gives the voice plugins (or just p) the owner's voice setting: they listen for the call word only while on
// and while nothing is stopped; a stop closes the microphone and a resume opens it again only if the switch is still on.
func (n *Agent) tellVoice(only *plugins.Plugin) {
	on := n.voiceAllowed()
	n.mu.Lock()
	word := n.callWord
	if !on {
		// The questions still waiting were asked before the stop or the switch: their answers stay in the person's chat
		// and are never spoken here, not even after a resume or the switch turned on again.
		n.voiceAskedBy = nil
	}
	n.mu.Unlock()
	for _, p := range n.mgr.Plugins() {
		if (only == nil || p == only) && p.HasCapability("voice") {
			if err := p.Voice(on, word); err != nil {
				n.log.Debug("voice setting not delivered", "plugin", p.Name(), "err", err)
			}
		}
	}
}

// voiceAsk sends a voice plugin's question to Bot (never into telemetry: what the person said is theirs) and remembers
// which plugin asked, so the answers reach it.
func (n *Agent) voiceAsk(pluginName string, data map[string]any) {
	id, _ := data["id"].(string)
	text, _ := data["text"].(string)
	lang, _ := data["lang"].(string)
	if id == "" || text == "" || len(id) > 64 || len(text) > 2000 {
		n.log.Warn("voice_ask from a plugin without id or text, or too long: dropped", "plugin", pluginName)
		return
	}
	// Decided and remembered under one lock, so a stop or a switch turned off at the same moment forgets it (tellVoice).
	n.mu.Lock()
	if !n.voiceOn || n.latch.State().Stopped() {
		n.mu.Unlock()
		n.log.Info("voice question dropped: voice is off or the machine is stopped", "plugin", pluginName, "id", id)
		return
	}
	if n.voiceAskedBy == nil {
		n.voiceAskedBy = map[string]string{}
	}
	if len(n.voiceAskedBy) > 100 {
		n.voiceAskedBy = map[string]string{}
	}
	n.voiceAskedBy[id] = pluginName
	n.mu.Unlock()
	n.log.Info("voice question to Vibe", "plugin", pluginName, "id", id, "chars", len(text))
	n.send(protocol.VoiceAsk{ID: id, Text: text, Lang: lang})
}

// voiceAnswer hands Bot's answer to the plugin that asked; a final answer (not working) forgets the question.
func (n *Agent) voiceAnswer(a protocol.VoiceAnswer) {
	n.mu.Lock()
	name := n.voiceAskedBy[a.ID]
	if a.State != "working" {
		delete(n.voiceAskedBy, a.ID)
	}
	n.mu.Unlock()
	p := n.mgr.Get(name)
	if name == "" || p == nil {
		n.log.Debug("voice_answer for no waiting question", "id", a.ID)
		return
	}
	if !n.voiceAllowed() {
		// Turned off or stopped since the question: the machine stays quiet (the answer is still in the person's chat).
		n.log.Info("voice answer not spoken: voice is off or the machine is stopped", "id", a.ID)
		return
	}
	if err := p.VoiceAnswer(a.ID, a.State, a.Text, a.URL); err != nil {
		n.log.Warn("voice answer not delivered", "plugin", name, "err", err)
	}
}

// command validates and routes one command. The synchronous part (checks, clamping, queueing to the plugin) keeps
// commands in arrival order; the reply is awaited on its own goroutine. deadline_ms is an absolute instant on the
// server's clock: it is compared with the link's estimate of that clock at receipt (serverNow), so a command that
// arrives after its deadline is nacked and never reaches a plugin, and a plugin gets only the time that is left. What is
// left becomes an instant on this machine (receipt + left): time the command then spends in the Agent and in the queue
// to the plugin counts against it, and the plugin is told the instant on the clock it shares with the Agent (plugins.md).
func (n *Agent) command(c protocol.Command, sentMS int64, seq uint64, received mono.Instant) {
	if c.ID == "" {
		n.log.Warn("command without id ignored", "kind", c.Kind)
		return
	}
	// A malformed id never came from Bot or a relay: it is not answered (the answer would echo it), not remembered (so
	// junk cannot push real ids out) and never run.
	if !protocol.ValidCommandID(c.ID) {
		n.log.Warn("command with a malformed id ignored", "kind", c.Kind, "id_bytes", len(c.ID))
		return
	}
	if c.Operator != nil {
		n.log.Debug("command", "id", c.ID, "ref", c.Ref, "kind", c.Kind, "robot", c.RobotID, "operator", c.Operator.Subject, "role", c.Operator.Role)
	}
	entry, seen := n.dedup.Begin(c.ID)
	switch seen {
	case safety.Repeat:
		go func() {
			select {
			case <-entry.Done():
				n.send(entry.Result())
			case <-time.After(10 * time.Second):
			}
		}()
		return
	case safety.Forgotten:
		// Handled before, and its answer is no longer kept (its deadline and the cache's time are over): whether it ran
		// is unknown here, and it is not run again. Decided before any plugin, approval or input guard sees it.
		n.send(protocol.Nack{ID: c.ID, FaultCode: protocol.FaultExpired,
			Message: "this command was already handled and its answer is no longer kept: its outcome is unknown, and it is not run again"})
		return
	case safety.Full:
		if c.Kind == protocol.KindHalt {
			// A stop is never refused for bookkeeping: it runs and is acked, just not remembered (stopping twice is
			// harmless).
			n.send(n.halt(c, received))
			return
		}
		n.send(protocol.Nack{ID: c.ID, FaultCode: protocol.FaultNotReady,
			Message: "too many commands are still inside their time limits on this machine: try again with a new id"})
		return
	}
	// Remember the id until its own deadline has passed (and some slack), so no flood of later commands can make a
	// repeat of it look new while that deadline still lets it run.
	if c.DeadlineMS > 0 {
		left, unc, _ := n.timeLeft(c.DeadlineMS, sentMS, received)
		if left += time.Duration(unc) * time.Millisecond; left > 0 {
			n.dedup.Hold(entry, time.Now().Add(left-mono.Since(received)+deadlineSlack))
		}
	}
	nack := func(code, msg string) {
		r := protocol.Nack{ID: c.ID, FaultCode: code, Message: msg}
		n.dedup.Complete(entry, r)
		n.send(r)
	}
	known := false
	for _, k := range protocol.Kinds {
		known = known || k == c.Kind
	}
	if !known {
		nack(protocol.FaultUnsupported, "unknown kind "+c.Kind)
		return
	}
	n.mu.Lock()
	limits, allowed, configured, session := n.limits, n.allowed, n.configured, n.session
	n.mu.Unlock()
	if c.Kind == protocol.KindHalt {
		r := n.halt(c, received)
		n.dedup.Complete(entry, r)
		n.send(r)
		return
	}
	if !configured {
		nack(protocol.FaultNotReady, "the server's config has not arrived on this connection yet")
		return
	}
	// A command decided under a turn that has since ended (its epoch is older than the newest halt's for this robot) never
	// reaches a driver. Bot already guarantees it is not sent after that halt; this holds even if frames were delayed.
	if last := n.haltEpoch(c.RobotID); c.TurnEpoch > 0 && c.TurnEpoch < last {
		nack(protocol.FaultExpired, fmt.Sprintf("from a turn that ended: epoch %d is older than the newest halt's %d", c.TurnEpoch, last))
		return
	}
	if allowed != nil && !allowed[c.Kind] {
		nack(protocol.FaultNotAllowed, c.Kind+" is not in this robot's allowed_commands")
		return
	}
	if c.Kind == protocol.KindHeadlight {
		n.headlight(c, entry, sentMS, seq, received, limits, nack)
		return
	}
	if n.capabilityOff(c.Kind) {
		nack(protocol.FaultNotAllowed, "turned off in Link: "+capabilityForKind[c.Kind]+" is off on this computer")
		return
	}
	if protocol.ComputerKinds[c.Kind] {
		n.computer(c, entry, sentMS, received, nack)
		return
	}
	if protocol.GuardedKinds[c.Kind] {
		st := n.latch.State()
		if st.Local {
			nack(protocol.FaultLocalStop, "stopped on the device with `openvibe-link stop`")
			return
		}
		if st.Remote {
			nack(protocol.FaultEstopped, st.RemoteReason)
			return
		}
	}
	deadline := limits.Deadline(0)
	var uncertainty *int64
	var unc int64
	if c.DeadlineMS > 0 {
		left, u, synced := n.timeLeft(c.DeadlineMS, sentMS, received)
		unc = u
		if protocol.GuardedKinds[c.Kind] {
			// Motion is timed only on a clock Agent can bound (Maticus, 2026-10-27): not before the connection's first
			// round trip, and not on a link whose fastest round trip is slower than MaxClockUncertaintyMS.
			if !synced {
				nack(protocol.FaultNotReady, "the link's clock is not synchronized yet: no round trip has been measured on this connection")
				return
			}
			if unc > protocol.MaxClockUncertaintyMS {
				nack(protocol.FaultNotReady, fmt.Sprintf("the link is too slow to time motion: its fastest round trip is %d ms (at most %d)", unc, protocol.MaxClockUncertaintyMS))
				return
			}
		}
		// deadline_ms is whole milliseconds, at least 1: a command with less than that left has none.
		if left < time.Millisecond {
			nack(protocol.FaultExpired, fmt.Sprintf("the deadline passed %d ms before the command arrived (counting %d ms of clock uncertainty)", max(0, ceilMS(-left)), unc))
			return
		}
		deadline = limits.Deadline(int(min(int64(left/time.Millisecond), int64(limits.MaxCommandMS)+1)))
		if synced && n.link != nil {
			uncertainty = &unc
		}
	}
	value, err := limits.Clamp(c.Kind, c.Value)
	if err != nil {
		var fe *safety.FaultError
		if errors.As(err, &fe) {
			nack(fe.Code, fe.Message)
		} else {
			nack(protocol.FaultBadValue, err.Error())
		}
		return
	}
	var actuator string
	if c.Kind == protocol.KindActuator {
		var v struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(value, &v)
		actuator = v.Name
	}
	p := n.mgr.Route(c.Kind, c.Target, actuator)
	if p == nil {
		nack(protocol.FaultUnsupported, "no driver on this device handles "+c.Kind)
		return
	}
	// The microphone hears the motors: its denoiser comes in as they start and goes as they stop (video/mic_motors.go).
	if c.Kind == protocol.KindDrive && n.mic != nil {
		n.mic.Motors(driveMoves(value), time.Now().Add(time.Duration(deadline)*time.Millisecond))
	}
	// Where it came from, unchanged, so a driver can check it without keeping old ids (Maticus, 2026-10-26, LOOI).
	prov := &plugins.Provenance{Session: session, Seq: seq, IssuedAtMS: sentMS, ExpiresAtMS: c.DeadlineMS, ClockUncertaintyMS: uncertainty}
	// The window counts from receipt, not from now: nothing the Agent does after the frame arrived extends it.
	expires := received.Add(time.Duration(deadline) * time.Millisecond)
	wait := p.BeginWith(n.ctx, c.ID, c.Kind, value, expires, c.Operator, c.TurnEpoch, prov)
	go func() {
		r := wait()
		var msg protocol.Message
		if r.OK {
			if c.Kind == protocol.KindHeadlight && len(r.Data) > 0 {
				// The LOOI driver's accepted-not-confirmed answer: stage=headlight_pending, admitted=true (or
				// headlight_refused, admitted=false when busy). It rides back to Bot in the ack's data.
				msg = protocol.AckData{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds(), Data: r.Data}
			} else {
				msg = protocol.Ack{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds()}
			}
		} else {
			msg = protocol.Nack{ID: c.ID, FaultCode: r.FaultCode, Message: r.Message}
		}
		n.dedup.Complete(entry, msg)
		n.send(msg)
	}()
}

// headlight passes one Bot-minted headlight to its driver. It is not a motion kind: it never renews a drive or
// head deadline. Bot's provenance is checked against the frame (session, seq, ts) and the original lifetime and
// deadline, at least 50 ms of the original 300 ms lifetime must be left when the frame is read, the shared
// 2 requests/second budget is spent, and the plugin gets deadline_ms ≤ 250 with expires_at_mono_ns at the
// original expiry on the shared clock. Its ack's data (stage headlight_pending/headlight_refused) is relayed to Bot.
func (n *Agent) headlight(c protocol.Command, entry *safety.Entry, sentMS int64, seq uint64, received mono.Instant, limits safety.Limits, nack func(code, msg string)) {
	pv := c.Provenance
	if pv == nil {
		nack(protocol.FaultBadValue, "headlight needs Bot's provenance")
		return
	}
	if pv.Session == "" || pv.Session != n.session {
		nack(protocol.FaultBadValue, "headlight provenance is for another link session")
		return
	}
	if pv.Seq != seq || pv.IssuedAtMS != sentMS {
		nack(protocol.FaultBadValue, "headlight provenance does not match its frame")
		return
	}
	if pv.ExpiresAtMS-pv.IssuedAtMS != HeadlightLifetimeMS {
		nack(protocol.FaultBadValue, fmt.Sprintf("headlight original lifetime is %d ms, not %d", pv.ExpiresAtMS-pv.IssuedAtMS, HeadlightLifetimeMS))
		return
	}
	if c.DeadlineMS <= pv.IssuedAtMS || c.DeadlineMS > pv.IssuedAtMS+HeadlightDeadlineMS {
		nack(protocol.FaultBadValue, fmt.Sprintf("headlight deadline is %d ms after issue, not 1..%d", c.DeadlineMS-pv.IssuedAtMS, HeadlightDeadlineMS))
		return
	}
	left, unc, synced := n.timeLeft(c.DeadlineMS, sentMS, received)
	if !synced {
		nack(protocol.FaultNotReady, "the link's clock is not synchronized yet: no round trip has been measured on this connection")
		return
	}
	if left < time.Millisecond {
		nack(protocol.FaultExpired, fmt.Sprintf("the deadline passed %d ms before the command arrived (counting %d ms of clock uncertainty)", max(0, ceilMS(-left)), unc))
		return
	}
	// The original expiry is what provenance.expires_at_ms says; what is left of it is the deadline's time left plus
	// the gap between the two. At least HeadlightReserveMS of that original 300 ms must remain on receipt, judged on the
	// link's estimate of the server's clock: the clock's uncertainty is spent once, above, where the worst case decides
	// whether the deadline has already passed. Counting it here as well refused every headlight on a connection whose
	// fastest round trip was slow (Maticus, 2026-11-12: 164 ms of uncertainty left "136 of 300 ms" on a fresh command).
	originalLeft := left + time.Duration(unc)*time.Millisecond + time.Duration(pv.ExpiresAtMS-c.DeadlineMS)*time.Millisecond
	if originalLeft < HeadlightReserveMS*time.Millisecond {
		nack(protocol.FaultExpired, fmt.Sprintf("only %d ms of the headlight's original %d ms lifetime was left on receipt (need at least %d)", max(0, originalLeft.Milliseconds()), HeadlightLifetimeMS, HeadlightReserveMS))
		return
	}
	value, err := limits.Clamp(c.Kind, c.Value)
	if err != nil {
		var fe *safety.FaultError
		if errors.As(err, &fe) {
			nack(fe.Code, fe.Message)
		} else {
			nack(protocol.FaultBadValue, err.Error())
		}
		return
	}
	p := n.mgr.Route(c.Kind, c.Target, "")
	if p == nil {
		nack(protocol.FaultUnsupported, "no driver on this device handles "+c.Kind)
		return
	}
	if !n.admitHeadlight(received) {
		msg := protocol.AckData{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds(),
			Data: json.RawMessage(`{"stage":"headlight_refused","admitted":false}`)}
		n.dedup.Complete(entry, msg)
		n.send(msg)
		return
	}
	prov := &plugins.Provenance{Session: pv.Session, Seq: pv.Seq, IssuedAtMS: pv.IssuedAtMS, ExpiresAtMS: pv.ExpiresAtMS, ClockUncertaintyMS: &unc}
	wait := p.BeginWithCap(n.ctx, c.ID, c.Kind, value, received.Add(originalLeft), HeadlightDeadlineMS, c.Operator, c.TurnEpoch, prov)
	go func() {
		r := wait()
		var msg protocol.Message
		if r.OK {
			if len(r.Data) > 0 {
				msg = protocol.AckData{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds(), Data: r.Data}
			} else {
				msg = protocol.Ack{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds()}
			}
		} else {
			msg = protocol.Nack{ID: c.ID, FaultCode: r.FaultCode, Message: r.Message}
		}
		n.dedup.Complete(entry, msg)
		n.send(msg)
	}()
}

// admitHeadlight spends one of the two headlight slots in any rolling second, shared by every source on this
// machine. A refused request is not recorded, so the next one a moment later can still go.
func (n *Agent) admitHeadlight(at mono.Instant) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.headlightAt) >= HeadlightPerSecond && at-n.headlightAt[0] < mono.Instant(time.Second) {
		return false
	}
	n.headlightAt = append(n.headlightAt, at)
	if len(n.headlightAt) > HeadlightPerSecond {
		n.headlightAt = n.headlightAt[len(n.headlightAt)-HeadlightPerSecond:]
	}
	return true
}

// computer runs one exec, fs or screen command: no clamping, a long reply window (the server's deadline, at most
// MaxComputerMS, else DefaultComputerMS), refused while the local stop or an stop is latched when it would change the
// machine, and answered with the plugin's data. The plugin applies its owner's control level.
func (n *Agent) computer(c protocol.Command, entry *safety.Entry, sentMS int64, received mono.Instant, nack func(code, msg string)) {
	if len(c.Value) > protocol.MaxComputerValue {
		nack(protocol.FaultBadValue, fmt.Sprintf("the value is larger than %d KB", protocol.MaxComputerValue/1024))
		return
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(c.Value, &obj) != nil || obj == nil {
		nack(protocol.FaultBadValue, "value must be a JSON object")
		return
	}
	// The deadline first, for screen_stream and desk.stream too (plan item 13): a start that arrives late never reaches
	// the plugin or OpenVibe.Live. Only what ends or hides a stream still runs late (streamEnds), as a halt does.
	window := int64(protocol.DefaultComputerMS)
	if c.DeadlineMS > 0 {
		left, _, _ := n.timeLeft(c.DeadlineMS, sentMS, received)
		if left < time.Millisecond && !streamEnds(c.Kind, c.Value) {
			nack(protocol.FaultExpired, fmt.Sprintf("the deadline passed %d ms before the command arrived", max(0, ceilMS(-left))))
			return
		}
		window = min(max(int64(left/time.Millisecond), 1), int64(protocol.MaxComputerMS))
	}
	if c.Kind == protocol.KindScreenStream {
		n.screenCommand(c, entry, received, nack)
		return
	}
	if c.Kind == protocol.KindDeskStream {
		n.deskStreamCommand(c, entry, received, nack)
		return
	}
	if protocol.ComputerActs(c.Kind, c.Value) {
		if code, msg := n.actingStopped(); code != "" {
			nack(code, msg)
			return
		}
	}
	p := n.mgr.Route(c.Kind, c.Target, "")
	if p == nil {
		nack(protocol.FaultUnsupported, "no driver on this device handles "+c.Kind+" (the computer plugin is off)")
		return
	}
	if c.Kind == protocol.KindFS && fsOp(c.Value) == "send" {
		n.fileSend(c, entry, p, int(window), nack)
		return
	}
	if c.Kind == protocol.KindInput {
		n.mu.Lock()
		n.inputs[c.ID] = true
		n.mu.Unlock()
	}
	commandValue := c.Value
	clearCommandValue := func() {}
	if c.Kind == protocol.KindBrowser {
		var err error
		commandValue, clearCommandValue, err = n.prepareBlindFill(c.Value)
		if err != nil {
			nack(protocol.FaultBadValue, "the blind sign-in grant is invalid or expired")
			return
		}
	}
	wait := p.BeginAs(n.ctx, c.ID, c.Kind, commandValue, int(window), c.Operator)
	clearCommandValue()
	go func() {
		r := wait()
		if c.Kind == protocol.KindInput {
			n.mu.Lock()
			delete(n.inputs, c.ID)
			if (r.OK && !skippedStep(r.Data)) || (!r.OK && r.FaultCode != protocol.FaultNotAllowed && r.FaultCode != protocol.FaultLocalStop) {
				n.inputEnded = time.Now() // it ran (or may have run part way)
			}
			n.mu.Unlock()
		}
		var msg protocol.Message
		switch {
		case r.OK && len(r.Data) > protocol.MaxAckData:
			msg = protocol.Nack{ID: c.ID, FaultCode: protocol.FaultBadValue, Message: fmt.Sprintf("the answer is larger than %d KB", protocol.MaxAckData/1024)}
		case r.OK:
			msg = protocol.AckData{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds(), Data: r.Data}
		default:
			msg = protocol.Nack{ID: c.ID, FaultCode: r.FaultCode, Message: r.Message}
		}
		n.mu.Lock()
		delete(n.approvals, c.ID)
		n.mu.Unlock()
		n.dedup.Complete(entry, msg)
		n.send(msg)
	}()
}

// streamEnds: the command only ends or hides a live stream (a screen_stream or desk.stream stop, a desk.stream
// curtain raised), so it runs even after its deadline: refusing it would leave the screen showing longer.
func streamEnds(kind string, raw json.RawMessage) bool {
	var v struct {
		Action string `json:"action"`
		Up     *bool  `json:"up"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	switch kind {
	case protocol.KindScreenStream:
		return v.Action == "stop"
	case protocol.KindDeskStream:
		return v.Action == "stop" || (v.Action == "curtain" && v.Up != nil && *v.Up)
	}
	return false
}

// actingStopped is the fault a computer command that changes the machine gets while a stop is latched ("" when none).
func (n *Agent) actingStopped() (code, msg string) {
	return actingStopFault(n.latch.State())
}

// actingStopFault is actingStopped for one latch state.
func actingStopFault(st safety.LatchState) (code, msg string) {
	switch {
	case st.Local:
		return protocol.FaultLocalStop, "stopped on the machine with `openvibe-link stop`: observe only"
	case st.Computer:
		return protocol.FaultLocalStop, "the stop on this computer needs a local `openvibe-link resume`: observe only"
	case st.Remote:
		return protocol.FaultEstopped, st.RemoteReason
	}
	return "", ""
}

// skippedStep: the answer to an input is a copilot proposal the person skipped, so nothing touched the mouse or keyboard
// and the input guard is not armed by it.
func skippedStep(data json.RawMessage) bool {
	var d struct {
		Done    *bool `json:"done"`
		Skipped bool  `json:"skipped"`
	}
	return json.Unmarshal(data, &d) == nil && d.Skipped && d.Done != nil && !*d.Done
}

// halt stops every plugin, notes the halt's turn epoch and returns its ack.
func (n *Agent) halt(c protocol.Command, received mono.Instant) protocol.Ack {
	n.noteHaltEpoch(c.RobotID, c.TurnEpoch)
	n.mgr.HaltAll(c.TurnEpoch)
	return protocol.Ack{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds()}
}

// noteHaltEpoch records a halt's turn_epoch for its robot (the newest wins); haltEpoch reads it (0: none seen).
func (n *Agent) noteHaltEpoch(robotID string, epoch int64) {
	if epoch <= 0 {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.haltEpochs == nil {
		n.haltEpochs = map[string]int64{}
	}
	if epoch > n.haltEpochs[robotID] {
		n.haltEpochs[robotID] = epoch
	}
}

func (n *Agent) haltEpoch(robotID string) int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.haltEpochs[robotID]
}

// timeLeft is how long a command stamped sentMS and received at received has before its deadline_ms, an instant on the
// server's clock, counted from the LATEST the server's clock can be at receipt: the link's estimate plus its bound
// (Link.ClockUncertainty: the connection's fastest round trip and the server's ts resolution). Everything is kept in
// nanoseconds, so no rounding can add time: left is exact, and unc, the bound reported in ms, is rounded up from
// nanoseconds (Maticus, 2026-10-27: 1,000,001 ns is 2 ms). synced is false while no round trip has been measured on the
// connection (left then counts from the bare estimate). Without a link (local commands) it is synced with no uncertainty.
func (n *Agent) timeLeft(deadlineMS, sentMS int64, received mono.Instant) (left time.Duration, unc int64, synced bool) {
	end := deadlineMS * int64(time.Millisecond)
	now := n.serverNow(sentMS, received)
	if n.link == nil {
		return time.Duration(end - now), 0, true
	}
	d, ok := n.link.ClockUncertainty()
	if !ok {
		return time.Duration(end - now), 0, false
	}
	return time.Duration(end-now) - d, ceilMS(d), true
}

// ceilMS is d in whole milliseconds, rounded up (d ≥ 0): a bound of 1,000,001 ns is 2 ms.
func ceilMS(d time.Duration) int64 {
	return int64((d + time.Millisecond - 1) / time.Millisecond)
}

// latchReason is the reason a latched stop gives a driver: the remote one when the platform set it, else the local one.
func latchReason(st safety.LatchState) string {
	switch {
	case st.Remote:
		return st.RemoteReason
	case st.Local:
		return st.LocalReason
	default:
		return "the computer's stop: `openvibe-link resume` on this machine releases it"
	}
}

// serverNow is the server's clock (epoch ns) when a frame stamped sentMS was received: the link's estimate, else the
// frame's own ts, else the wall clock now (later than the receipt, so never more time).
func (n *Agent) serverNow(sentMS int64, received mono.Instant) int64 {
	if n.link != nil {
		if ns, ok := n.link.ServerNow(received); ok {
			return ns
		}
	}
	if sentMS > 0 {
		return sentMS * int64(time.Millisecond)
	}
	return time.Now().UnixNano()
}

func (n *Agent) send(m protocol.Message) {
	if n.relayResult(m) {
		return
	}
	if n.link == nil {
		return
	}
	if err := n.link.Send(m); err != nil && !errors.Is(err, link.ErrOffline) {
		n.log.Warn("send failed", "type", m.MessageType(), "err", err)
	}
}

// ---- latch ----

// Computer stop is independent of the robot protocol's remotely cleared latch.
func (n *Agent) hasComputer() bool {
	if n.opt.Config == nil {
		return false
	}
	for _, p := range n.opt.Config.Plugins {
		if p.Name == "computer" && !p.Disabled {
			return true
		}
	}
	return false
}

func (n *Agent) applyPluginLatch(st safety.LatchState, resume bool) {
	for _, p := range n.mgr.Plugins() {
		if st.Stopped() || (st.Computer && p.Name() == "computer") {
			cause := plugins.EstopRemote
			if st.Local || st.Computer && p.Name() == "computer" {
				cause = plugins.EstopLocal
			}
			p.Estop(cause, latchReason(st))
		} else if resume {
			p.Resume()
		}
	}
}

func (n *Agent) onLatch(st safety.LatchState) {
	if n.worker != nil {
		n.worker.SetStopped(stopFault(st)) // kills every job at once while stopped
	}
	if st.Stopped() || st.Computer {
		n.log.Warn("stop latched", "remote", st.Remote, "local", st.Local, "computer", st.Computer)
	} else {
		n.log.Warn("stop cleared; motion allowed again")
	}
	if st.Stopped() || st.Computer {
		n.stopDeskStream(true) // Revoke before the plugin's ordinary capture-ended event can arrive.
	}
	n.applyPluginLatch(st, true)
	n.endFileSends(st)
	n.endRestreamTests(st)
	n.tellVoice(nil) // a stop closes the voice plugins' microphone; a resume reopens it only while the owner's switch is on

	n.sendEstopState()
	n.sendStatus()
}

// StopHeld is whether a stop is latched now (local, remote or the computer's): what sends from this machine outside
// the Agent (the service's restream) sends nothing while it is. A latch read from disk at the start counts: a node
// that starts stopped is stopped from its first moment.
func (n *Agent) StopHeld() bool { return stopHeld(n.latch.State()) }

// OnStopChange calls f after every change of the latch, with StopHeld then. f must not block.
func (n *Agent) OnStopChange(f func(held bool)) {
	n.latch.OnChange(func(st safety.LatchState) { f(stopHeld(st)) })
}

func stopHeld(st safety.LatchState) bool { return st.Stopped() || st.Computer }

func (n *Agent) pollLatch(ctx context.Context) {
	t := time.NewTicker(n.opt.LatchPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := n.latch.Reload(); err != nil {
				n.log.Error("latch file", "err", err)
			}
		}
	}
}

// sendEstopState reports the device's latch. Bot reads latched:true as "this device is stopped" and latches the robot
// (so the local kill switch shows on the panel and the gate stops sending motion); latched:false is a report only
// and never clears the owner's latch. robot_id names the robot when the device serves exactly one.
func (n *Agent) sendEstopState() {
	if !n.reporting() {
		return
	}
	n.mu.Lock()
	var robot string
	if len(n.robotIDs) == 1 {
		robot = n.robotIDs[0]
	}
	n.mu.Unlock()
	st := n.latch.State()
	n.send(protocol.EstopState{Latched: st.Stopped(), By: "device", At: time.Now().UTC().Format(time.RFC3339Nano),
		RobotID: robot, LocalStop: st.Local, Reason: estopReason(st)})
}

// estopReason is what stopped the device: the local stop's reason while it holds, else the server's.
func estopReason(st safety.LatchState) string {
	if st.Local && st.LocalReason != "" {
		return st.LocalReason
	}
	return st.RemoteReason
}

// ---- plugin output ----

func (n *Agent) pump(ctx context.Context) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case o := <-n.mgr.Output():
			n.output(o)
		case <-t.C:
			n.flushTelemetry(false)
		}
	}
}

func (n *Agent) output(o plugins.Output) {
	switch o.Kind {
	case plugins.OutTelemetry:
		n.mu.Lock()
		if n.telemetry == nil {
			n.telemetry = map[string]map[string]any{}
		}
		n.telemetry[o.Plugin] = o.Data
		delete(n.telemDown, o.Plugin)
		n.mu.Unlock()
	case plugins.OutEvent:
		name, _ := o.Data["name"].(string)
		// Vibe by voice: a question goes to Bot on its own (never as a telemetry event); a voice plugin that has just
		// started asks for the owner's setting.
		if name == "voice_ask" {
			n.voiceAsk(o.Plugin, o.Data)
			return
		}
		if name == "voice_ready" {
			n.tellVoice(n.mgr.Get(o.Plugin))
			return
		}
		if name == "desk_stream_ended" {
			sid, _ := o.Data["sid"].(string)
			n.deskStreamEnded(o.Plugin, sid)
			return // private lifecycle signal, not telemetry for Bot
		}
		if name == "curtain" {
			n.deskCurtainEvent(o.Plugin, o.Data)
			if heartbeat, _ := o.Data["heartbeat"].(bool); heartbeat {
				return // the stream's one-second liveness beat, not an event for the log or Bot
			}
		}
		fields := map[string]any{}
		for k, v := range o.Data {
			if k != "name" {
				fields[k] = v
			}
		}
		if len(fields) == 0 {
			fields = nil
		}
		redactApprovalEvent(name, fields)
		n.log.Info("plugin event", "plugin", o.Plugin, "event", name)
		if name == "screen_stream_ended" {
			sid, _ := o.Data["sid"].(string)
			n.screenEnded(o.Plugin, sid)
		}
		n.trackApproval(o.Plugin, name, o.Data, o.At, o.Approval)
		n.mu.Lock()
		n.events = append(n.events, protocol.Event{Name: name, Driver: o.Plugin, TS: o.At.UnixMilli(), Fields: fields})
		n.mu.Unlock()
		n.flushTelemetry(true)
	case plugins.OutVideo:
		if stream, _ := o.Data["stream"].(string); stream == "screen" {
			n.screenFrame(o)
			return
		}
		n.mu.Lock()
		j, from := n.jpeg, n.jpegFrom
		n.mu.Unlock()
		if j != nil && (from == "" || from == o.Plugin) {
			if p, ok := o.Data["path"].(string); ok {
				j.Push(p)
			}
		}
	case plugins.OutLocalStop:
		// A driver's own stop: everything stops at once, then the local latch is persisted with its reason. It is
		// never a clear: nothing a plugin says releases a latch.
		reason, _ := o.Data["reason"].(string)
		if reason = safety.CleanReason(reason); reason == "" {
			reason = o.Plugin + " stop"
		}
		n.mgr.EstopAll(plugins.EstopDriver, reason)
		if _, err := n.latch.SetLocalWith(reason); err != nil {
			n.log.Error("a plugin latched the local stop, but the latch could not be saved", "plugin", o.Plugin, "err", err)
		}
	case plugins.OutState:
		n.retireTelemetry(o)
		n.deskPluginState(o)
		n.screenPluginState(o)
		n.sendStatus()
	case plugins.OutFault:
		n.deskPluginFault(o)
		n.screenPluginFault(o)
		n.sendStatus()
	case plugins.OutDescribe:
		// Status carries each plugin's describe: one that changed (an ai model became ready) is said at once, not at
		// the next state change or the half-hourly machine read.
		n.sendStatus()
	}
}

// telemClearFrames is how many empty frames follow a retired frame when no other plugin reports anything: Bot keeps a
// machine's last frame until a new one comes and drops a sample that arrives inside its 2 Hz window, so one empty
// frame could be lost and leave the retired sensors (an AI speed, a battery) shown as current.
const telemClearFrames = 3

// retireTelemetry: a plugin whose process is not running (starting again, down, stopped) no longer reports; the frame
// its last process sent is not sent again or shown in status until the new process reports (AW-03: a speed measured
// by a process that is gone is not the machine's current speed). Faulted is a running process and keeps its frame.
func (n *Agent) retireTelemetry(o plugins.Output) {
	state, _ := o.Data["state"].(string)
	if state == plugins.StateReady || state == plugins.StateFaulted {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, had := n.telemetry[o.Plugin]; !had || n.telemDown[o.Plugin] {
		return
	}
	if n.telemDown == nil {
		n.telemDown = map[string]bool{}
	}
	n.telemDown[o.Plugin] = true
	n.telemClear = telemClearFrames
}

// liveTelemetry is the latest frame of each plugin whose process is running; call with n.mu held.
func (n *Agent) liveTelemetry() map[string]map[string]any {
	if len(n.telemDown) == 0 {
		return n.telemetry
	}
	live := make(map[string]map[string]any, len(n.telemetry))
	for name, d := range n.telemetry {
		if !n.telemDown[name] {
			live[name] = d
		}
	}
	return live
}

// flushTelemetry sends at most one telemetry frame per telemetry interval (≥ 500 ms: ≤ 2 Hz). Events go out at the
// next 100 ms tick even inside the interval, so a cliff is not held back by the rate limit of sensor data.
func (n *Agent) flushTelemetry(eventsOnly bool) {
	if t, ok := n.telemetryFrame(eventsOnly); ok {
		n.send(t)
	}
}

// telemetryFrame is the frame flushTelemetry sends now, if any. A frame with no sensor data is sent only for events, or
// right after a plugin's frame was retired (telemClear), so Bot replaces what it holds.
func (n *Agent) telemetryFrame(eventsOnly bool) (protocol.Telemetry, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	due := time.Since(n.lastTelem) >= time.Duration(n.telemMS)*time.Millisecond
	if !due && len(n.events) == 0 {
		return protocol.Telemetry{}, false
	}
	if eventsOnly && !due && time.Since(n.lastTelem) < 100*time.Millisecond {
		return protocol.Telemetry{}, false
	}
	t := protocol.Telemetry{Events: n.events}
	n.events = nil
	clear := false
	if due {
		t = mergeTelemetry(n.liveTelemetry(), t.Events)
		n.lastTelem = time.Now()
		if t.Battery != nil || t.Voltage != nil || len(t.Sensors) > 0 || t.RSSI != nil {
			n.telemClear = 0
		} else if n.telemClear > 0 {
			n.telemClear--
			clear = true
		}
	}
	if !clear && t.Battery == nil && t.Voltage == nil && len(t.Sensors) == 0 && t.RSSI == nil && len(t.Events) == 0 {
		return protocol.Telemetry{}, false
	}
	return t, true
}

func mergeTelemetry(per map[string]map[string]any, events []protocol.Event) protocol.Telemetry {
	t := protocol.Telemetry{Events: events}
	names := make([]string, 0, len(per))
	for k := range per {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		d := per[name]
		// Plugins report battery {percent, volts}; Bot wants battery as a 0..1 fraction and voltage in volts.
		if b, ok := d["battery"].(map[string]any); ok && t.Battery == nil && t.Voltage == nil {
			if p := num(b["percent"]); p != nil {
				frac := math.Max(0, math.Min(1, *p/100))
				t.Battery = &frac
			}
			t.Voltage = num(b["volts"])
		}
		if r := num(d["rssi"]); r != nil && t.RSSI == nil {
			v := int(*r)
			t.RSSI = &v
		}
		if s, ok := d["sensors"].(map[string]any); ok {
			if t.Sensors == nil {
				t.Sensors = map[string]any{}
			}
			for k, v := range s {
				if _, taken := t.Sensors[k]; taken {
					k = name + "." + k
				}
				t.Sensors[k] = v
			}
		}
		if f, ok := d["faults"].([]any); ok && len(f) > 0 {
			if t.Sensors == nil {
				t.Sensors = map[string]any{}
			}
			t.Sensors[name+".faults"] = f
		}
	}
	return t
}

func num(v any) *float64 {
	if f, ok := v.(float64); ok {
		return &f
	}
	return nil
}

// ---- video ----

func (n *Agent) startVideo(ctx context.Context) {
	if n.pub == nil {
		return
	}
	src := n.chooseSource(ctx)
	if src == nil {
		n.log.Info("no camera to publish")
		return
	}
	n.mu.Lock()
	n.videoSrc = src.Name()
	n.mu.Unlock()
	n.log.Info("publishing video", "source", src.Name())
	// The microphone runs beside the camera; with one, the Go publisher carries the picture and the sound together
	// (ov-desk publishes video only).
	if n.mic != nil {
		go n.mic.Run(ctx)
	}
	// v0.78: a camera program's H.264 is published by ov-desk itself (Rust end to end, as the screen is since v0.77);
	// the Go publisher takes over where ov-desk is missing, older, or finds no UDP path (it relays through TURN).
	if cs, ok := src.(*video.CommandSource); ok && n.mic == nil {
		if argv := cameraPublishArgv(cs.Argv, n.camWHIP); argv != nil {
			np := &video.NativePublisher{Argv: argv, Env: cs.Env, Key: n.camKey, Log: n.log}
			n.camNative.Store(np)
			err := np.Run(ctx)
			n.camNative.Store(nil)
			if err == nil || ctx.Err() != nil {
				return
			}
		}
	}
	n.pub.Run(ctx, src)
}

// cameraPublishArgv is `ov-desk publish -whip <url> -- <camera command>`, or nil where ov-desk cannot publish here
// (not Linux, no ov-desk, OPENVIBE_CAMERA_PUBLISH=0, or no WHIP URL).
func cameraPublishArgv(command []string, whip string) []string {
	if runtime.GOOS != "linux" || len(command) == 0 || whip == "" || os.Getenv("OPENVIBE_CAMERA_PUBLISH") == "0" {
		return nil
	}
	exe := deskExe()
	if exe == "" {
		return nil
	}
	return append([]string{exe, "publish", "-whip", whip, "--"}, command...)
}

// deskExe finds ov-desk the way the computer plugin does: OPENVIBE_DESK_EXE, then PATH, then beside this binary.
func deskExe() string {
	if p := os.Getenv("OPENVIBE_DESK_EXE"); p != "" && filepath.IsAbs(p) && filepath.Base(p) == "ov-desk" {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			return p
		}
	}
	if p, err := exec.LookPath("ov-desk"); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
	}
	if self, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(self), "ov-desk")
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// cameraStallAfter: a camera program that writes nothing for this long is restarted (video.CommandSource.StallAfter).
// Under OpenRestream's 20 s media-stall end, so a hung camera is back before the stream is ended.
const cameraStallAfter = 8 * time.Second

// chooseSource applies video.source. For "auto" it waits (up to 20 s) for the plugins to describe their cameras.
func (n *Agent) chooseSource(ctx context.Context) video.Source {
	vc := n.opt.Config.Video
	fps := vc.FPS
	switch vc.Source {
	case "test":
		return &video.TestPattern{W: vc.Width, H: vc.Height, FPS: fps}
	case "command":
		return &video.CommandSource{Argv: vc.Command, StallAfter: cameraStallAfter, Log: n.log}
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		all := true
		for _, info := range n.mgr.Infos() {
			if info.Describe == nil {
				all = false
				continue
			}
			if vc.Source == "plugin" && vc.Plugin != "" && info.Name != vc.Plugin {
				continue
			}
			cam, _ := info.Describe.Capabilities["camera"].(map[string]any)
			if cam == nil {
				continue
			}
			if argv := strSlice(cam["h264_command"]); len(argv) > 0 && vc.Source == "auto" {
				if _, err := exec.LookPath(argv[0]); err == nil {
					return &video.CommandSource{Argv: argv, StallAfter: cameraStallAfter, Log: n.log}
				}
				n.log.Warn("camera program not found", "plugin", info.Name, "program", argv[0])
			}
			if j, _ := cam["jpeg"].(bool); j {
				src := &video.JPEGSource{FFmpeg: vc.FFmpeg, FPS: fps, Log: n.log}
				n.mu.Lock()
				n.jpeg, n.jpegFrom = src, info.Name
				n.mu.Unlock()
				return src
			}
			if s, _ := cam["source"].(string); s == "test_pattern" {
				return &video.TestPattern{W: vc.Width, H: vc.Height, FPS: fps}
			}
		}
		if all || time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func strSlice(v any) []string {
	a, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, x := range a {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ---- status and local control ----

// Status is what `openvibe-link status` prints. It never contains the credential or the publish key.
type Status struct {
	Version   string            `json:"version"`
	DeviceID  string            `json:"device_id,omitempty"`
	Principal string            `json:"principal,omitempty"` // lnk_… of a Network-paired machine
	Server    string            `json:"server,omitempty"`
	Paired    bool              `json:"paired"`
	Uptime    string            `json:"uptime"`
	Link      LinkStatus        `json:"link"`
	Latch     safety.LatchState `json:"latch"`
	Limits    safety.Limits     `json:"limits"`
	Plugins   []PluginStatus    `json:"plugins"`
	Video     VideoStatus       `json:"video"`
	Screen    ScreenStatus      `json:"screen"`
	Voice     string            `json:"voice,omitempty"` // local setting, not microphone telemetry
	// Desk stream is the agent's own stream, when one is running (Agent Streams S1).
	DeskStream *stream.Status     `json:"desk_stream,omitempty"`
	ConfigDir  string             `json:"config_dir"`
	StateDir   string             `json:"state_dir"`
	Telemetry  protocol.Telemetry `json:"telemetry"`
	// Jobs are the worker's jobs not ended yet; empty when the worker is off.
	Jobs []worker.JobInfo `json:"jobs"`
	// Roles are what the machine does for the network, as the owner set them on the hub (plan L34): the ids of the
	// catalogue. Empty when the owner set none.
	Roles []string `json:"roles,omitempty"`
	// Shares are the OpenVibe Connect shares this Agent keeps up (CON-4): their port, address, whether the tunnel is
	// up and how many requests the app answered. Empty when the Agent serves none.
	Shares []connect.Status `json:"shares,omitempty"`
	// Browsing is what this computer's browsing exit really carried for its owner's cloud desks (plan 386); absent
	// when it does not offer its connection.
	Browsing *egress.ActivityStatus `json:"browsing,omitempty"`
}

type LinkStatus struct {
	Connected  bool   `json:"connected"`
	RTTMS      int64  `json:"rtt_ms,omitempty"`
	Reconnects int64  `json:"reconnects"`
	LastError  string `json:"last_error,omitempty"`
}

type PluginStatus struct {
	Name         string          `json:"name"`
	State        string          `json:"state"`
	Driver       string          `json:"driver,omitempty"`
	Version      string          `json:"version,omitempty"`
	Restarts     int             `json:"restarts"`
	PID          int             `json:"pid,omitempty"`
	Fault        *protocol.Fault `json:"fault,omitempty"`
	Capabilities map[string]any  `json:"capabilities,omitempty"`
}

type VideoStatus struct {
	State     string `json:"state"`
	Source    string `json:"source,omitempty"`
	Frames    int64  `json:"frames"`
	LastError string `json:"last_error,omitempty"`
}

func (n *Agent) Status() Status {
	s := Status{Version: n.opt.Version, Latch: n.latch.State(), ConfigDir: n.opt.Paths.ConfigDir, StateDir: n.opt.Paths.StateDir,
		Uptime: time.Since(n.started).Round(time.Second).String()}
	if n.opt.Creds != nil {
		s.Paired, s.DeviceID, s.Principal, s.Server = true, n.opt.Creds.DeviceID, n.opt.Creds.Principal, n.opt.Creds.Server
	}
	n.mu.Lock()
	known, on, word := n.voiceStatusKnown, n.voiceOn, n.callWord
	s.Limits = n.limits
	s.Video.Source = n.videoSrc
	s.Telemetry = mergeTelemetry(n.liveTelemetry(), nil)
	s.Roles = append([]string(nil), n.roles...)
	n.mu.Unlock()
	if n.link != nil {
		st := n.link.Stats()
		s.Link = LinkStatus{Connected: st.Connected, RTTMS: st.RTT.Milliseconds(), Reconnects: st.Reconnects, LastError: st.LastError}
	}
	for _, i := range n.mgr.Infos() {
		ps := PluginStatus{Name: i.Name, State: i.State, Restarts: i.Restarts, PID: i.PID, Fault: i.Fault}
		if i.Describe != nil {
			ps.Driver, ps.Version, ps.Capabilities = i.Describe.Driver, i.Describe.Version, i.Describe.Capabilities
		}
		s.Plugins = append(s.Plugins, ps)
	}
	s.Voice = localVoiceLabel(known, on, word, s.Latch.Stopped(), s.Plugins)
	s.Jobs = []worker.JobInfo{}
	if n.worker != nil {
		s.Jobs = n.worker.Jobs()
	}
	s.Screen = n.screenStatus()
	s.DeskStream = n.deskStreamStatus()
	s.Shares = connect.LiveShares()
	s.Browsing = n.browsingStatus()
	s.Video.State = video.StateOff
	if np := n.camNative.Load(); np != nil {
		s.Video.State, s.Video.Frames, s.Video.LastError = np.State(), np.Frames(), np.LastError()
	} else if n.pub != nil {
		s.Video.State, s.Video.Frames, s.Video.LastError = n.pub.State(), n.pub.Frames(), n.pub.LastError()
	}
	return s
}

// browsingStatus is what this computer's browsing exit carried; a shared desk host says it is off (startPanel never
// starts the exit there), a machine that never offered its connection shows nothing.
func (n *Agent) browsingStatus() *egress.ActivityStatus {
	if a := n.browsing.Load(); a != nil {
		b := a.Status()
		return &b
	}
	if n.sharesDesks() {
		return &egress.ActivityStatus{State: "off", Problem: "a shared desk host never offers its connection"}
	}
	return nil
}

// localVoiceLabel reports only what Link knows locally. A ready plugin is not
// proof that the OS granted a microphone: don't announce actual audio capture.
func localVoiceLabel(known, on bool, word string, stopped bool, pp []PluginStatus) string {
	if !known {
		return "unavailable"
	}
	if !on {
		return "off"
	}
	if stopped {
		return "paused by stop"
	}
	for _, p := range pp {
		if _, ok := p.Capabilities["voice"]; !ok || p.State != plugins.StateReady || p.Fault != nil {
			continue
		}
		word = strings.TrimSpace(word)
		if word == "" {
			word = "hey vibe"
		}
		return "set to listen for “" + safety.DisplayText(word) + "”"
	}
	return "not ready"
}

// reporting is whether status and estop_state may go out: only once this connection's config has been applied.
func (n *Agent) reporting() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.configured
}

// readMachine reads what the machine is now and every half hour, and sends it with a status.
func (n *Agent) readMachine(ctx context.Context) {
	for {
		m := specs.Read(n.opt.Paths.StateDir)
		n.machineMu.Lock()
		n.machine = &m
		n.machineMu.Unlock()
		n.sendStatus()
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Minute):
		}
	}
}

func (n *Agent) sendStatus() {
	if !n.reporting() {
		return
	}
	st := n.latch.State()
	s := protocol.Status{Firmware: "openvibe-link-" + n.opt.Version, Capabilities: map[string]any{}, AgentVersion: n.opt.Version,
		DeviceKind: n.opt.Config.DeviceKind, OS: runtime.GOOS, Arch: runtime.GOARCH, EstopLatched: st.Stopped(), LocalStop: st.Local,
		Drivers: []protocol.DriverStatus{}, Faults: []protocol.Fault{}}
	n.machineMu.Lock()
	if n.machine != nil {
		s.Machine = *n.machine
	}
	n.machineMu.Unlock()
	for _, i := range n.mgr.Infos() {
		d := protocol.DriverStatus{Name: i.Name, State: i.State}
		if i.Describe != nil {
			d.Driver, d.Version, d.Capabilities = i.Describe.Driver, i.Describe.Version, i.Describe.Capabilities
			s.Capabilities[i.Name] = i.Describe.Capabilities
		}
		s.Drivers = append(s.Drivers, d)
		if i.Fault != nil {
			s.Faults = append(s.Faults, *i.Fault)
		}
	}
	if c := n.jobs.runtimeClasses(); len(c) > 0 {
		caps := n.opt.Config.Worker.Caps.WithDefaults()
		s.Capabilities[protocol.CapWorker] = protocol.WorkerCapabilities{Capabilities: protocol.WorkerCapabilityNames(c), RuntimeClasses: c, MaxJobs: caps.MaxJobs,
			MaxTTLMS: caps.MaxTTLMS, MaxWallMS: caps.MaxWallMS, MaxCPUMS: caps.MaxCPUMS,
			MaxMemBytes: caps.MaxMemBytes, MaxOutputBytes: caps.MaxOutputBytes,
			ServeOthers: n.opt.Config.Worker.ServeOthers, Egress: n.opt.Config.Worker.Egress}
	}
	if np := n.camNative.Load(); np != nil {
		s.Video = np.State()
	} else if n.pub != nil {
		s.Video = n.pub.State()
	}
	n.send(s)
}

// redactApprovalEvent keeps approval detail (a shell line can quote stdin or a decoded command) out of the
// shared telemetry records: the full summary lives only in the private approval view (Approvals, the person
// on this machine), never in events sent onward.
func redactApprovalEvent(name string, fields map[string]any) {
	if name != "approval" && name != "approval_done" {
		return
	}
	if _, ok := fields["summary"]; ok {
		fields["summary"] = "[redacted]"
	}
}

// trackApproval keeps the list `openvibe-link approvals` shows from the computer plugin's approval events.
func (n *Agent) trackApproval(plugin, name string, data map[string]any, at time.Time, binding *plugins.ApprovalRequest) {
	id, _ := data["id"].(string)
	if id == "" || binding == nil || (name != "approval" && name != "approval_done") {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if name == "approval_done" {
		if a, ok := n.approvals[id]; ok && a.binding == binding {
			delete(n.approvals, id)
		}
		return
	}
	p := n.mgr.Get(plugin)
	if p == nil || !p.ApprovalValid(binding) {
		return
	}
	if _, exists := n.approvals[id]; exists {
		return
	}
	if len(n.approvals) >= 64 {
		return
	}
	a := approvalFromEvent(data)
	a.ID, a.CommandID, a.binding, a.Plugin, a.At = binding.Nonce, id, binding, plugin, at.UnixMilli()
	n.approvals[id] = a
	n.appendActivityLocked(waitingActivity(a))
}

// approvalFromEvent reads what the plugin's approval event says of a request.
func approvalFromEvent(data map[string]any) Approval {
	var a Approval
	a.Kind, _ = data["kind"].(string)
	a.Summary, _ = data["summary"].(string)
	if e, ok := data["expires_s"].(float64); ok {
		a.ExpiresS = int64(e)
	}
	a.Copilot, _ = data["copilot"].(bool)
	a.Editable, _ = data["editable"].(bool)
	a.Editable = a.Editable && a.Copilot
	a.Private, _ = data["private"].(bool)
	return a
}

// waitingActivity is the panel's activity line for a new request: never a private request's detail.
func waitingActivity(a Approval) string {
	what := strings.TrimSpace(safety.DisplayText(a.publicText()))
	if what == "" {
		what = strings.TrimSpace(safety.DisplayText(a.Kind))
	}
	return "Your agent is waiting for you: " + what
}

// Approvals lists the computer commands waiting for an answer on the machine, oldest first.
func (n *Agent) Approvals() []Approval {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]Approval, 0, len(n.approvals))
	for id, a := range n.approvals {
		if a.Plugin == "machine-access" {
			out = append(out, a)
			continue
		}
		p := n.mgr.Get(a.Plugin)
		if p == nil || !p.ApprovalValid(a.binding) {
			delete(n.approvals, id)
			continue
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At < out[j].At || (out[i].At == out[j].At && out[i].ID < out[j].ID) })
	return out
}

// drivingLocked: an input command runs (it is in flight and not waiting for approval) or finished under InputGuard ago.
func (n *Agent) drivingLocked() bool {
	for id := range n.inputs {
		if _, waiting := n.approvals[id]; !waiting {
			return true
		}
	}
	return !n.inputEnded.IsZero() && time.Since(n.inputEnded) < InputGuard
}

// tellTray passes the tray's presence to the plugins that handle computer kinds: at once when it quits, at most every
// trayRetell while it runs.
func (n *Agent) tellTray(on bool) {
	n.mu.Lock()
	if on && !n.trayToldAt.IsZero() && time.Since(n.trayToldAt) < trayRetell {
		n.mu.Unlock()
		return
	}
	if on {
		n.trayToldAt = time.Now()
	} else {
		n.trayToldAt = time.Time{}
	}
	n.mu.Unlock()
	if n.mgr == nil {
		return
	}
	seen := map[*plugins.Plugin]bool{}
	for kind := range protocol.ComputerKinds {
		if p := n.mgr.Route(kind, "", ""); p != nil && !seen[p] {
			seen[p] = true
			_ = p.Tray(on, trayTTL)
		}
	}
}

func (n *Agent) control(r localctl.Request) localctl.Response {
	switch r.Cmd {
	case localctl.CmdApprovals:
		b, err := json.Marshal(n.Approvals())
		if err != nil {
			return localctl.Response{Error: err.Error()}
		}
		return localctl.Response{OK: true, Data: b}
	case localctl.CmdMCP:
		return n.mcpControl(r.ID, r.Agent, r.Data)
	case localctl.CmdAccess:
		return n.accessControl(r.ID, r.Data)
	case localctl.CmdApprove, localctl.CmdDeny:
		if err := n.answerApproval(r.ID, r.Cmd == localctl.CmdApprove); err != nil {
			return localctl.Response{Error: err.Error()}
		}
		return localctl.Response{OK: true}
	case localctl.CmdEdit:
		if err := n.editApproval(r.ID, r.Text); err != nil {
			return localctl.Response{Error: err.Error()}
		}
		return localctl.Response{OK: true}
	case localctl.CmdTray:
		n.tellTray(r.On)
		return localctl.Response{OK: true}
	case localctl.CmdPartyHost:
		if err := n.startParty(r.ID); err != nil {
			return localctl.Response{Error: err.Error()}
		}
		return localctl.Response{OK: true}
	case localctl.CmdPartyStop:
		if err := n.stopParty(r.ID); err != nil {
			return localctl.Response{Error: err.Error()}
		}
		return localctl.Response{OK: true}
	case localctl.CmdFirstRun:
		// The guided first run's one event per step, sent on this connection (the installer starts the service before
		// the guide, so a second device connection would replace it). Only a first-run event for a known step goes on.
		var t protocol.Telemetry
		if len(r.Data) == 0 || len(r.Data) > 16<<10 {
			return localctl.Response{Error: "first_run: no events"}
		}
		if err := json.Unmarshal(r.Data, &t); err != nil || len(t.Events) == 0 || len(t.Events) > 16 {
			return localctl.Response{Error: "first_run: the data is not a telemetry frame with events"}
		}
		for _, e := range t.Events {
			if !firstrun.ValidEvent(e) {
				return localctl.Response{Error: "first_run: only link.first_run events for a known step are accepted"}
			}
		}
		if !n.reporting() {
			return localctl.Response{Error: "first_run: the Link is not connected to OpenVibe.Bot yet"}
		}
		// One event per telemetry frame, as the step names say.
		for _, e := range t.Events {
			n.mu.Lock()
			n.events = append(n.events, e)
			n.mu.Unlock()
			n.flushTelemetry(true)
		}
		return localctl.Response{OK: true}
	case localctl.CmdStop:
		if err := n.stopEverything("openvibe-link stop"); err != nil {
			return localctl.Response{Error: "stopped, but the latch could not be saved: " + err.Error()}
		}
		return localctl.Response{OK: true}
	case localctl.CmdQuit:
		// Not a stop: nothing is latched, so the next start drives as before (Maticus, 2026-10-26: a script that
		// stopped the Agent with `stop` left it latched, and had to kill the process to end it).
		if !n.opt.CanQuit {
			return localctl.Response{Error: "this Link runs as a system service, which would start it again: stop it there " +
				"(sudo systemctl stop openvibe-link; on Windows, Services), or remove it with `openvibe-link uninstall`"}
		}
		n.log.Info("quit by its owner (openvibe-link quit)")
		n.mgr.StopAll(plugins.StopShutdown) // at once; Run stops everything again on the way out
		n.quitting.Store(true)
		go func() { time.Sleep(100 * time.Millisecond); n.quit() }() // after this answer is written
		return localctl.Response{OK: true}
	case localctl.CmdResume:
		if err := n.resumeEverything(); err != nil {
			return localctl.Response{Error: err.Error()}
		}
		return localctl.Response{OK: true}
	case localctl.CmdPanel:
		u := n.PanelURL()
		if u == "" {
			return localctl.Response{Error: "Link's window is not running on this Agent"}
		}
		b, err := json.Marshal(map[string]string{"url": u})
		if err != nil {
			return localctl.Response{Error: err.Error()}
		}
		return localctl.Response{OK: true, Data: b}
	case localctl.CmdStatus, localctl.CmdPlugins:
		b, err := json.Marshal(n.Status())
		if err != nil {
			return localctl.Response{Error: err.Error()}
		}
		return localctl.Response{OK: true, Data: b}
	}
	return localctl.Response{Error: fmt.Sprintf("unknown command %q", strings.TrimSpace(r.Cmd))}
}

// driveMoves says whether a drive value turns the wheels: any of its numbers (x, y, rotation, speed, turn …) away from 0.
func driveMoves(value json.RawMessage) bool {
	var v map[string]any
	if json.Unmarshal(value, &v) != nil {
		return false
	}
	for _, x := range v {
		if f, ok := x.(float64); ok && (f > 0.02 || f < -0.02) {
			return true
		}
	}
	return false
}
