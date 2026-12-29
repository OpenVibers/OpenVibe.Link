//go:build !windows

package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/fakebot"
	"github.com/OpenVibers/OpenVibe.Link/internal/link"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/panel"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
	"github.com/OpenVibers/OpenVibe.Link/internal/video"
	"github.com/gorilla/websocket"
)

func init() {
	plugins.HeartbeatInterval = 100 * time.Millisecond
	plugins.BackoffMin = 50 * time.Millisecond
}

func f64(v float64) *float64 { return &v }

type env struct {
	t      *testing.T
	srv    *fakebot.Server
	whip   *video.WHIPReceiver
	node   *Agent
	conn   *fakebot.Conn
	record string
	paths  config.Paths
	cancel context.CancelFunc
	done   chan struct{}
	// holdAcks: the fake Bot leaves heartbeats unanswered (no measured round trip); connAt: when the current
	// connection began (nextConn), so waitSynced only counts a round trip measured on it.
	holdAcks bool
	connAt   time.Time
}

// start pairs a Agent running the real Python dry-run plugin with the fake Bot server and waits until the plugin is
// ready and the link is up.
func start(t *testing.T) *env {
	t.Helper()
	return startWith(t, nil, true)
}

// startWith is start with prep run on the fake server before pairing; ready false returns once the device has
// connected, without waiting for its first status.
func startWith(t *testing.T, prep func(*fakebot.Server), ready bool) *env {
	t.Helper()
	return startWithPlugin(t, prep, ready, nil)
}

// startWithPlugin is startWith with the one plugin replaced (the headlight tests run a tiny Python driver that
// describes the headlight kind; every other test runs the bundled dry-run plugin).
func startWithPlugin(t *testing.T, prep func(*fakebot.Server), ready bool, plugin *config.PluginConfig) *env {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("end-to-end tests run on unix")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	root, _ := filepath.Abs("../..")
	home, err := os.MkdirTemp("", "ovn") // short: the control socket path must stay under ~100 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	paths := config.HomePaths(home)

	srv := fakebot.New()
	t.Cleanup(srv.Close)
	srv.Config = protocol.Config{HeartbeatMS: 100, Limits: protocol.Limits{MaxSpeed: f64(0.5), MaxTurn: f64(0.4), MaxCommandMS: 1000},
		AllowedCommands: append([]string(nil), protocol.Kinds...)}
	srv.AddCode("TEST2345")
	if prep != nil {
		prep(srv)
	}
	creds, err := link.Pair(context.Background(), nil, srv.URL(), protocol.PairRequest{Code: "TEST2345", AgentVersion: "test",
		DeviceKind: "onboard", Drivers: []string{"dryrun"}})
	if err != nil {
		t.Fatal(err)
	}
	whip := &video.WHIPReceiver{PublishKey: creds.PublishKey.Reveal()}
	srv.SetWHIP(whip)
	t.Cleanup(whip.Close)

	record := filepath.Join(home, "record.jsonl")
	cfg := config.Default()
	cfg.Python = py
	cfg.Plugins = []config.PluginConfig{{Name: "dryrun", Config: map[string]any{"record": record, "log_commands": false},
		Env: map[string]string{"PYTHONPATH": filepath.Join(root, "plugins/sdk") + string(os.PathListSeparator) + filepath.Join(root, "plugins/dryrun")}}}
	if plugin != nil {
		cfg.Plugins = []config.PluginConfig{*plugin}
	}
	cfg.Video = config.VideoConfig{Source: "auto", Width: 64, Height: 48, FPS: 10, WHIPURL: srv.URL() + "/whip/" + creds.DeviceID}

	n, err := New(Options{Config: cfg, Paths: paths, Creds: creds, Version: "test", HeartbeatInterval: 100 * time.Millisecond,
		LinkBackoffMin: 50 * time.Millisecond, VideoLoopback: true, LatchPoll: 50 * time.Millisecond,
		Log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		CodesAgents: func() []panel.CodesAgent { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { n.Run(ctx); close(done) }()
	e := &env{t: t, srv: srv, whip: whip, node: n, record: record, paths: paths, cancel: cancel, done: done,
		holdAcks: srv.HoldHeartbeatAcks}
	t.Cleanup(e.stop)
	e.conn = e.nextConn()
	if ready {
		e.waitReady()
		if !e.holdAcks {
			e.waitSynced()
		}
	}
	return e
}

func (e *env) stop() {
	e.cancel()
	select {
	case <-e.done:
	case <-time.After(10 * time.Second):
		e.t.Error("node did not stop")
	}
}

func (e *env) nextConn() *fakebot.Conn {
	e.t.Helper()
	e.connAt = time.Now()
	c, err := e.srv.NextConn(10 * time.Second)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

// waitSynced waits until the current connection (the one nextConn last returned) has a measured round trip, so timed
// motion is accepted on it: the link is up since after that connection began, and its clock has a bound.
func (e *env) waitSynced() {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := e.node.link.Stats()
		_, ok := e.node.link.ClockUncertainty()
		if ok && st.Connected && st.Since.UnixMilli() >= e.connAt.UnixMilli()-1 {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatal("no round trip measured on the connection")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *env) waitReady() {
	e.t.Helper()
	_, err := e.conn.Expect(protocol.TypeStatus, 20*time.Second, func(m protocol.Message) bool {
		s := m.(protocol.Status)
		return len(s.Drivers) == 1 && s.Drivers[0].State == plugins.StateReady
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

var seq int

func (e *env) cmd(kind, value string, deadline int) protocol.Message {
	e.t.Helper()
	seq++
	id := "cmd-" + strings.ReplaceAll(e.t.Name(), "/", "-") + "-" + string(rune('a'+seq%26)) + time.Now().Format("150405.000000")
	return e.cmdID(id, kind, value, deadline)
}

func (e *env) cmdID(id, kind, value string, deadline int) protocol.Message {
	e.t.Helper()
	if protocol.GuardedKinds[kind] && !e.holdAcks {
		e.waitSynced() // motion is timed only on a bounded clock
	}
	if err := e.conn.Command(protocol.Command{ID: id, Kind: kind, Value: json.RawMessage(value)}, deadline); err != nil {
		e.t.Fatal(err)
	}
	r, err := e.conn.Reply(id, 5*time.Second)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

type rec struct {
	T          float64         `json:"t"`
	What       string          `json:"what"`
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Value      json.RawMessage `json:"value"`
	DeadlineMS int             `json:"deadline_ms"`
	WasMoving  bool            `json:"was_moving"`
	Provenance *struct {
		Session            string `json:"session"`
		Seq                uint64 `json:"seq"`
		IssuedAtMS         int64  `json:"issued_at_ms"`
		ExpiresAtMS        int64  `json:"expires_at_ms"`
		ClockUncertaintyMS *int64 `json:"clock_uncertainty_ms"`
	} `json:"provenance"`
}

func (e *env) records() []rec {
	f, err := os.Open(e.record)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []rec
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r rec
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

// waitStop waits until the plugin records a stop after the given number of records, and returns how long it took.
func (e *env) waitStop(after int, within time.Duration) time.Duration {
	e.t.Helper()
	start := time.Now()
	for time.Since(start) < within {
		r := e.records()
		for i := after; i < len(r); i++ {
			if r[i].What == "stop" && r[i].WasMoving {
				return time.Since(start)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("no stop within %s; records: %+v", within, e.records()[after:])
	return 0
}

func isAck(m protocol.Message) bool { _, ok := m.(protocol.Ack); return ok }

func nackCode(m protocol.Message) string {
	if n, ok := m.(protocol.Nack); ok {
		return n.FaultCode
	}
	return ""
}

func TestPairConnectAndStatus(t *testing.T) {
	e := start(t)
	reqs := e.srv.PairRequests()
	if len(reqs) != 1 || reqs[0].Code != "TEST2345" {
		t.Fatalf("%+v", reqs)
	}
	var sawEstopState bool
	for _, f := range e.conn.Frames() {
		if f.Type == protocol.TypeEstopState {
			sawEstopState = true
			if m := f.Msg.(protocol.EstopState); m.Latched || m.RobotID != fakebot.RobotID {
				t.Fatalf("estop_state on a fresh device: %+v", m)
			}
			if r := f.Msg.(protocol.EstopState).RobotID; r != fakebot.RobotID {
				t.Fatalf("estop_state robot_id %q on a one-robot device", r)
			}
		}
	}
	if !sawEstopState {
		t.Fatal("no estop_state after connect")
	}
	// A device serving several robots cannot name one: robot_id is left out.
	e.conn.Send(protocol.Hello{SessionID: "sess_2", DeviceID: "dev_1", RobotIDs: []string{fakebot.RobotID, "rob_other"}})
	e.conn.Send(protocol.Estop{Latched: false, By: "usr_owner"})
	if _, err := e.conn.Expect(protocol.TypeEstopState, 2*time.Second, func(m protocol.Message) bool { return m.(protocol.EstopState).RobotID == "" }); err != nil {
		t.Fatal(err)
	}
	if e.srv.CredentialSeenInURL() {
		t.Fatal("credential in URL")
	}
	resp, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdStatus}, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var st Status
	json.Unmarshal(resp.Data, &st)
	if !st.Paired || !st.Link.Connected || len(st.Plugins) != 1 || st.Plugins[0].Driver != "dryrun" || st.Limits.MaxSpeed != 0.5 {
		t.Fatalf("%+v", st)
	}
	// The status (and so `openvibe-link status`) never shows the credential or publish key.
	if strings.Contains(string(resp.Data), e.node.opt.Creds.Credential.Reveal()) || strings.Contains(string(resp.Data), e.node.opt.Creds.PublishKey.Reveal()) {
		t.Fatal("secret in status")
	}
}

func TestCommandsClampedAndIdempotent(t *testing.T) {
	e := start(t)
	id := "dup-1"
	if r := e.cmdID(id, "drive", `{"throttle":2,"steer":-1}`, 300); !isAck(r) {
		t.Fatalf("%+v", r)
	}
	if r := e.cmdID(id, "drive", `{"throttle":2,"steer":-1}`, 300); !isAck(r) {
		t.Fatalf("duplicate: %+v", r)
	}
	var drives []rec
	for _, r := range e.records() {
		if r.What == "command" && r.ID == id {
			drives = append(drives, r)
		}
	}
	if len(drives) != 1 {
		t.Fatalf("executed %d times", len(drives))
	}
	var v map[string]float64
	json.Unmarshal(drives[0].Value, &v)
	if v["throttle"] != 0.5 || v["steer"] != -0.4 {
		t.Fatalf("not clamped to the owner limits: %s", drives[0].Value)
	}
	// The plugin gets what is left of the 300 ms window (transit on loopback takes a few ms of it; the clock estimate
	// rounds to whole milliseconds).
	if d := drives[0].DeadlineMS; d < 150 || d > 305 {
		t.Fatalf("deadline %d", d)
	}
	// Deadlines are capped at max_command_ms, counted from the Agent's receipt: the plugin gets the cap less the time
	// the command then spent in the Agent and its queue (Agent 0.18).
	e.cmd("drive", `{"throttle":0.1}`, 60000)
	r := e.records()
	if last := r[len(r)-1]; last.DeadlineMS > 1000 || last.DeadlineMS < 900 {
		t.Fatalf("deadline not capped: %d", last.DeadlineMS)
	}
	if c := nackCode(e.cmd("drive", `{"throttle":"fast"}`, 300)); c != protocol.FaultBadValue {
		t.Fatalf("%q", c)
	}
	if c := nackCode(e.cmd("teleport", `{}`, 300)); c != protocol.FaultUnsupported {
		t.Fatalf("%q", c)
	}
	if r := e.cmd("say", `{"text":"hello"}`, 300); !isAck(r) {
		t.Fatalf("%+v", r)
	}
}

func TestDeadlineStops(t *testing.T) {
	e := start(t)
	n := len(e.records())
	e.cmd("drive", `{"throttle":0.3}`, 300)
	d := e.waitStop(n, 2*time.Second)
	if d < 200*time.Millisecond {
		t.Fatalf("stopped after %s, before the deadline", d)
	}
}

func TestLinkLossStops(t *testing.T) {
	e := start(t)
	n := len(e.records())
	e.cmd("drive", `{"throttle":0.3}`, 1000)
	e.conn.Close()
	if d := e.waitStop(n, 2*time.Second); d > 500*time.Millisecond {
		t.Fatalf("link loss stop took %s", d)
	}
	// It reconnects, and nothing is replayed.
	e.conn = e.nextConn()
	e.waitReady()
}

func TestMissedHeartbeatsStop(t *testing.T) {
	e := start(t)
	n := len(e.records())
	e.cmd("drive", `{"throttle":0.3}`, 1000)
	e.conn.Mute()
	if d := e.waitStop(n, 2*time.Second); d > 600*time.Millisecond {
		t.Fatalf("deadman stop took %s", d)
	}
}

// TestRobotEstopLatchedUntilOwnerClears: the remote latch is the server's to clear, and the owner clears it
// with `estop latched:false`. The computer plugin is the one exception: an stop on a computer waits for a
// local `openvibe-link resume` (TestComputerRemoteStopRequiresLocalResume).
func TestRobotEstopLatchedUntilOwnerClears(t *testing.T) {
	e := start(t)
	n := len(e.records())
	e.cmd("drive", `{"throttle":0.3}`, 1000)
	e.conn.Send(protocol.Estop{Latched: true, By: "usr_owner"})
	e.waitStop(n, time.Second)
	if _, err := e.conn.Expect(protocol.TypeEstopState, 2*time.Second, func(m protocol.Message) bool { return m.(protocol.EstopState).Latched }); err != nil {
		t.Fatal(err)
	}
	if c := nackCode(e.cmd("drive", `{"throttle":0.3}`, 300)); c != protocol.FaultEstopped {
		t.Fatalf("%q", c)
	}
	if !isAck(e.cmd("halt", `{}`, 300)) {
		t.Fatal("halt refused")
	}
	// Persisted: a restarted Agent comes back latched.
	l, _ := safety.OpenLatch(e.paths.LatchFile())
	if !l.State().Remote {
		t.Fatal("stop not persisted")
	}
	// Survives a reconnect.
	e.conn.Close()
	e.conn = e.nextConn()
	if _, err := e.conn.Expect(protocol.TypeEstopState, 5*time.Second, func(m protocol.Message) bool { return m.(protocol.EstopState).Latched }); err != nil {
		t.Fatal(err)
	}
	e.conn.Send(protocol.Estop{Latched: false, By: "usr_owner"})
	if _, err := e.conn.Expect(protocol.TypeEstopState, 2*time.Second, func(m protocol.Message) bool { return !m.(protocol.EstopState).Latched }); err != nil {
		t.Fatal(err)
	}
	if r := e.cmd("drive", `{"throttle":0.3}`, 300); !isAck(r) {
		t.Fatalf("after clear: %+v", r)
	}
}

func TestLocalKillSwitch(t *testing.T) {
	e := start(t)
	n := len(e.records())
	e.cmd("drive", `{"throttle":0.3}`, 1000)
	if _, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdStop}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	e.waitStop(n, time.Second)
	if c := nackCode(e.cmd("drive", `{"throttle":0.3}`, 300)); c != protocol.FaultLocalStop {
		t.Fatalf("%q", c)
	}
	// The owner's clear (estop latched:false) does not clear the local kill switch.
	e.conn.Send(protocol.Estop{Latched: false, By: "usr_owner"})
	time.Sleep(100 * time.Millisecond)
	if c := nackCode(e.cmd("drive", `{"throttle":0.3}`, 300)); c != protocol.FaultLocalStop {
		t.Fatalf("after server clear: %q", c)
	}
	if _, err := localctl.Call(e.paths.SocketPath(), localctl.Request{Cmd: localctl.CmdResume}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if r := e.cmd("drive", `{"throttle":0.3}`, 300); !isAck(r) {
		t.Fatalf("after resume: %+v", r)
	}
}

func TestKillSwitchThroughFileWhenSocketUnused(t *testing.T) {
	e := start(t)
	n := len(e.records())
	e.cmd("drive", `{"throttle":0.3}`, 1000)
	if err := safety.WriteLocalFile(e.paths.LatchFile(), true); err != nil {
		t.Fatal(err)
	}
	e.waitStop(n, time.Second)
	if c := nackCode(e.cmd("drive", `{"throttle":0.3}`, 300)); c != protocol.FaultLocalStop {
		t.Fatalf("%q", c)
	}
}

func TestPluginCrashRestartsStopped(t *testing.T) {
	e := start(t)
	pid := e.node.mgr.Get("dryrun").Info().PID
	syscall.Kill(pid, syscall.SIGKILL)
	deadline := time.Now().Add(10 * time.Second)
	for {
		i := e.node.mgr.Get("dryrun").Info()
		if i.Restarts >= 1 && i.State == plugins.StateReady && i.PID != pid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not restarted: %+v", i)
		}
		time.Sleep(20 * time.Millisecond)
	}
	r := e.records()
	// The restarted plugin ran setup and stopped before taking commands.
	if len(r) < 2 || r[len(r)-2].What != "setup" || r[len(r)-1].What != "stop" {
		t.Fatalf("restart records: %+v", r)
	}
	if !isAck(e.cmd("drive", `{"throttle":0.1}`, 300)) {
		t.Fatal("not driving after restart")
	}
}

func TestShutdownStops(t *testing.T) {
	e := start(t)
	n := len(e.records())
	e.cmd("drive", `{"throttle":0.3}`, 1000)
	e.cancel()
	<-e.done
	found := false
	for _, r := range e.records()[n:] {
		found = found || (r.What == "stop" && r.WasMoving)
	}
	if !found {
		t.Fatalf("no stop on shutdown: %+v", e.records()[n:])
	}
}

func TestVideoAndTelemetry(t *testing.T) {
	// Video and telemetry, not the link's timing: Bot's real 1 s heartbeat. With the 100 ms one a slow runner (macOS,
	// -race on one CPU) hears nothing for 200 ms, the link reconnects, and the test is left reading a closed connection.
	e := startWith(t, func(s *fakebot.Server) { s.Config.HeartbeatMS = 1000 }, true)
	deadline := time.Now().Add(20 * time.Second)
	for e.whip.Packets.Load() < 10 {
		if time.Now().After(deadline) {
			t.Fatalf("no video: %+v", e.node.Status().Video)
		}
		time.Sleep(50 * time.Millisecond)
	}
	f, err := e.conn.Expect(protocol.TypeTelemetry, 5*time.Second, func(m protocol.Message) bool { return m.(protocol.Telemetry).Battery != nil })
	if err != nil {
		t.Fatal(err)
	}
	if tl := f.Msg.(protocol.Telemetry); tl.Battery == nil || tl.Sensors["distance_cm"] == nil {
		t.Fatalf("%+v", tl)
	}
	// ≤ 2 Hz.
	var times []int64
	for _, fr := range e.conn.Frames() {
		if fr.Type == protocol.TypeTelemetry && fr.Msg.(protocol.Telemetry).Battery != nil {
			times = append(times, fr.TS)
		}
	}
	for i := 1; i < len(times); i++ {
		if times[i]-times[i-1] < 450 {
			t.Fatalf("telemetry faster than 2 Hz: %v", times)
		}
	}
}

// ── LOOI headlights (Maticus, 2026-11-11) ────────────────────────────────────────────────────────────────────────
// Bot mints a headlight with an original 300 ms lifetime and a ≤250 ms deadline; Link passes it to the driver as
// the note's envelope (deadline_ms ≤ 250, expires_at_mono_ns on the shared clock, Bot's provenance, operator and
// turn_epoch), holds 50 ms of the original lifetime on receipt, shares two requests a second across sources, and
// relays the driver's stage=headlight_pending/headlight_refused ack data back to Bot.

func headlightPlugin(t *testing.T) (*env, string) {
	t.Helper()
	return headlightPluginWith(t, nil)
}

// headlightPluginWith is headlightPlugin with prep run on the fake server first (a slow path, say).
func headlightPluginWith(t *testing.T, prep func(*fakebot.Server)) (*env, string) {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	root, _ := filepath.Abs("../..")
	record := filepath.Join(t.TempDir(), "headlight.jsonl")
	e := startWithPlugin(t, prep, true, &config.PluginConfig{
		Name:    "headlight",
		Command: []string{py, filepath.Join(root, "internal/agent/testdata/headlight_plugin.py")},
		Config:  map[string]any{"record": record},
	})
	return e, record
}

type headlightRec struct {
	ID              string             `json:"id"`
	Kind            string             `json:"kind"`
	Value           json.RawMessage    `json:"value"`
	DeadlineMS      int                `json:"deadline_ms"`
	ExpiresAtMonoNS *int64             `json:"expires_at_mono_ns"`
	Operator        *protocol.Operator `json:"operator"`
	TurnEpoch       int64              `json:"turn_epoch"`
	Provenance      *struct {
		Session            string `json:"session"`
		Seq                uint64 `json:"seq"`
		IssuedAtMS         int64  `json:"issued_at_ms"`
		ExpiresAtMS        int64  `json:"expires_at_ms"`
		ClockUncertaintyMS *int64 `json:"clock_uncertainty_ms"`
	} `json:"provenance"`
}

func readHeadlight(t *testing.T, path string) []headlightRec {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil && len(b) > 0 {
			var out []headlightRec
			for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
				var r headlightRec
				if json.Unmarshal([]byte(line), &r) == nil {
					out = append(out, r)
				}
			}
			if len(out) > 0 {
				return out
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the headlight plugin recorded no command in %s", path)
	return nil
}

func ackData(t *testing.T, r protocol.Message) map[string]any {
	t.Helper()
	ad, ok := r.(protocol.AckData)
	if !ok {
		t.Fatalf("not an ack with data: %#v", r)
	}
	var out map[string]any
	if err := json.Unmarshal(ad.Data, &out); err != nil {
		t.Fatalf("ack data %s: %v", ad.Data, err)
	}
	return out
}

func headlightCommand(t *testing.T, e *env, id string, on bool, deadline int, prov *protocol.CommandProvenance) protocol.Message {
	t.Helper()
	cmd := protocol.Command{ID: id, Kind: protocol.KindHeadlight, Value: json.RawMessage(`{"on":` + map[bool]string{true: "true", false: "false"}[on] + `}`), Operator: &protocol.Operator{Subject: "usr_test", Role: "operator"}, TurnEpoch: 4242, Provenance: prov}
	if err := e.conn.Command(cmd, deadline); err != nil {
		t.Fatal(err)
	}
	r, err := e.conn.Reply(id, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestHeadlightEnvelopeAndAckData(t *testing.T) {
	e, record := headlightPlugin(t)
	r := headlightCommand(t, e, "hl-1", true, HeadlightDeadlineMS, &protocol.CommandProvenance{})
	if d := ackData(t, r); d["stage"] != "headlight_pending" || d["admitted"] != true {
		t.Fatalf("ack data %v", d)
	}
	// The fake plugin reports telemetry; the Agent relays it to Bot.
	if _, err := e.conn.Expect(protocol.TypeTelemetry, 5*time.Second, func(m protocol.Message) bool {
		t, ok := m.(protocol.Telemetry)
		if !ok {
			return false
		}
		s, _ := t.Sensors["p7_headlight"].(map[string]any)
		return s != nil && s["commanded"] == true
	}); err != nil {
		t.Fatal(err)
	}
	got := readHeadlight(t, record)[0]
	if got.Kind != protocol.KindHeadlight || string(got.Value) != `{"on":true}` {
		t.Fatalf("plugin got %+v", got)
	}
	if got.DeadlineMS < 1 || got.DeadlineMS > HeadlightDeadlineMS {
		t.Fatalf("plugin deadline_ms %d", got.DeadlineMS)
	}
	if got.ExpiresAtMonoNS == nil || *got.ExpiresAtMonoNS == 0 {
		t.Fatalf("no expires_at_mono_ns: %+v", got)
	}
	if got.Operator == nil || got.Operator.Subject != "usr_test" || got.Operator.Role != "operator" || got.TurnEpoch != 4242 {
		t.Fatalf("operator/turn_epoch: %+v", got)
	}
	p := got.Provenance
	if p == nil || p.Session == "" || p.Seq == 0 || p.IssuedAtMS == 0 || p.ExpiresAtMS-p.IssuedAtMS != HeadlightLifetimeMS {
		t.Fatalf("provenance: %+v", p)
	}
	if p.Session != e.conn.SessionID || p.ClockUncertaintyMS == nil {
		t.Fatalf("provenance session/clock uncertainty: %+v (hello %s)", p, e.conn.SessionID)
	}
}

// On a connection whose fastest round trip is slow (a large clock uncertainty), a fresh headlight still reaches the
// driver: the reserve is judged on the clock estimate, the uncertainty only on whether the deadline has passed
// (Maticus, 2026-11-12: 164 ms of uncertainty refused every headlight as "136 of 300 ms left").
//
// The heartbeat is 300 ms here, not the suite's 100 ms: the link is declared lost after two heartbeats without a frame,
// and with acks 170 ms late the first one could land past a 200 ms deadman. The link then reconnected under the test,
// which wrote its command on the old socket ("broken pipe", the v0.64.0 release run).
func TestHeadlightReserveOnASlowLink(t *testing.T) {
	e, record := headlightPluginWith(t, func(s *fakebot.Server) {
		s.HeartbeatAckDelay = 170 * time.Millisecond
		s.Config.HeartbeatMS = 300
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if d, ok := e.node.link.ClockUncertainty(); ok && d >= 160*time.Millisecond {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no slow round trip measured")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := e.node.link.Stats().Reconnects; n != 0 {
		t.Fatalf("the slow link reconnected %d times: its acks must stay inside the deadman", n)
	}
	r := headlightCommand(t, e, "hl-slow", true, HeadlightDeadlineMS, &protocol.CommandProvenance{})
	if d := ackData(t, r); d["stage"] != "headlight_pending" {
		t.Fatalf("a fresh headlight on a slow link was refused: %#v", r)
	}
	got := readHeadlight(t, record)[0]
	if got.Provenance == nil || got.Provenance.ClockUncertaintyMS == nil || *got.Provenance.ClockUncertaintyMS < 160 {
		t.Fatalf("the driver is told the link's uncertainty: %+v", got.Provenance)
	}
	// A frame that really sat 150 ms on the way is still refused.
	cmd := protocol.Command{ID: "hl-slow-late", Kind: protocol.KindHeadlight, Value: json.RawMessage(`{"on":false}`), Provenance: &protocol.CommandProvenance{}}
	if err := e.conn.CommandLate(cmd, HeadlightDeadlineMS, 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	late, err := e.conn.Reply("hl-slow-late", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := late.(protocol.Nack); !ok || n.FaultCode != protocol.FaultExpired {
		t.Fatalf("the late headlight was not refused expired: %#v", late)
	}
}

func TestHeadlightReserveAndRefusals(t *testing.T) {
	e, _ := headlightPlugin(t)
	// 0.62.0: 50 ms of the original 300 ms is enough (P7's tray takes 50 or more). A frame that spent 150 ms on the way
	// still has 150 ms left: sent. One that spent 260 ms is past its 250 ms deadline (40 ms of lifetime left): never sent.
	// With the deadline at most 250 ms into a 300 ms life, a command inside its deadline always has over 50 ms left.
	ok := protocol.Command{ID: "hl-150", Kind: protocol.KindHeadlight, Value: json.RawMessage(`{"on":true}`), Provenance: &protocol.CommandProvenance{}}
	if err := e.conn.CommandLate(ok, HeadlightDeadlineMS, 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	r, err := e.conn.Reply("hl-150", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if d := ackData(t, r); d["admitted"] != true {
		t.Fatalf("a headlight with 150 ms left was refused: %#v", r)
	}
	cmd := protocol.Command{ID: "hl-late", Kind: protocol.KindHeadlight, Value: json.RawMessage(`{"on":false}`), Provenance: &protocol.CommandProvenance{}}
	if err := e.conn.CommandLate(cmd, HeadlightDeadlineMS, 260*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	r, err = e.conn.Reply("hl-late", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := r.(protocol.Nack); !ok || n.FaultCode != protocol.FaultExpired {
		t.Fatalf("the late headlight was not refused expired: %#v", r)
	}
	// Provenance is checked against the frame: another session, another seq, another lifetime or a deadline over
	// 250 ms is a bad value, never a plugin call.
	cases := []struct {
		name     string
		deadline int
		prov     *protocol.CommandProvenance
	}{
		{"session", HeadlightDeadlineMS, &protocol.CommandProvenance{Session: "sess_other"}},
		{"seq", HeadlightDeadlineMS, &protocol.CommandProvenance{Seq: 999}},
		{"lifetime", HeadlightDeadlineMS, &protocol.CommandProvenance{ExpiresAtMS: time.Now().Add(400 * time.Millisecond).UnixMilli()}},
		{"deadline", HeadlightDeadlineMS + 10, &protocol.CommandProvenance{}},
	}
	for _, c := range cases {
		cmd := protocol.Command{ID: "hl-" + c.name, Kind: protocol.KindHeadlight, Value: json.RawMessage(`{"on":true}`), Provenance: c.prov}
		if err := e.conn.Command(cmd, c.deadline); err != nil {
			t.Fatal(err)
		}
		r, err := e.conn.Reply("hl-"+c.name, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if n, ok := r.(protocol.Nack); !ok || n.FaultCode != protocol.FaultBadValue {
			t.Fatalf("%s: %#v", c.name, r)
		}
	}
	// Explicit on/off only: no toggle, no other key.
	bad := protocol.Command{ID: "hl-bad", Kind: protocol.KindHeadlight, Value: json.RawMessage(`{"on":"yes"}`), Provenance: &protocol.CommandProvenance{}}
	if err := e.conn.Command(bad, HeadlightDeadlineMS); err != nil {
		t.Fatal(err)
	}
	r, err = e.conn.Reply("hl-bad", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := r.(protocol.Nack); !ok || n.FaultCode != protocol.FaultBadValue {
		t.Fatalf("odd on: %#v", r)
	}
}

// A deploy of Bot closes the link with 1012: every plugin is stopped with cause link_restart, so a driver can stop its
// motors without latching a stop of its own (Maticus, 11-12). Any other end is link_lost.
func TestServerRestartStopsWithLinkRestart(t *testing.T) {
	e, record := headlightPlugin(t)
	e.conn.CloseWith(websocket.CloseServiceRestart, "restarting")
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(record + ".stops")
		if strings.Contains(string(b), "link_restart") {
			if strings.Contains(string(b), "link_lost") {
				t.Fatalf("a restart also stopped as link_lost: %q", b)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no link_restart stop: %q", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestHeadlightTwoPerSecond(t *testing.T) {
	e, _ := headlightPlugin(t)
	for i := 0; i < HeadlightPerSecond; i++ {
		r := headlightCommand(t, e, "hl-rate-"+string(rune('a'+i)), true, HeadlightDeadlineMS, &protocol.CommandProvenance{})
		if d := ackData(t, r); d["admitted"] != true {
			t.Fatalf("request %d refused: %v", i, d)
		}
	}
	r := headlightCommand(t, e, "hl-rate-c", false, HeadlightDeadlineMS, &protocol.CommandProvenance{})
	if d := ackData(t, r); d["stage"] != "headlight_refused" || d["admitted"] != false {
		t.Fatalf("the third in a second was not refused: %v", d)
	}
	time.Sleep(1100 * time.Millisecond)
	r = headlightCommand(t, e, "hl-rate-d", false, HeadlightDeadlineMS, &protocol.CommandProvenance{})
	if d := ackData(t, r); d["admitted"] != true {
		t.Fatalf("the next second was refused: %v", d)
	}
}

func TestRedactApprovalEventSummary(t *testing.T) {
	fields := map[string]any{"id": "c1", "kind": "exec", "summary": "shell line (PowerShell): deploy --token hunter2-sentinel"}
	redactApprovalEvent("approval", fields)
	if fields["summary"] != "[redacted]" {
		t.Fatalf("approval summary must be redacted in shared records, got %v", fields["summary"])
	}
	if fields["id"] != "c1" || fields["kind"] != "exec" {
		t.Fatalf("non-summary approval fields untouched: %v", fields)
	}
	done := map[string]any{"summary": "shell line (PowerShell): deploy --token hunter2-sentinel"}
	redactApprovalEvent("approval_done", done)
	if done["summary"] != "[redacted]" {
		t.Fatalf("approval_done summary must be redacted too, got %v", done["summary"])
	}
	other := map[string]any{"summary": "keep me"}
	redactApprovalEvent("screen_stream", other)
	if other["summary"] != "keep me" {
		t.Fatalf("non-approval events untouched, got %v", other["summary"])
	}
}

// A shell line's approval (the plugin marks it private) keeps its detail out of the general activity and the panel's
// running list; the private approval view (Approvals, the tray's menu) still has the whole summary.
func TestPrivateApprovalDetailStaysOutOfActivity(t *testing.T) {
	const secret = "DECODED-SENTINEL-7f3a"
	a := approvalFromEvent(map[string]any{"kind": "exec", "private": true, "expires_s": float64(60),
		"summary": "run shell line (PowerShell): Remove-Item " + secret + "; executable pwsh"})
	if !a.Private || !strings.Contains(a.Summary, secret) {
		t.Fatalf("the approval view keeps the whole summary and the private mark: %+v", a)
	}
	if got := waitingActivity(a); strings.Contains(got, secret) || !strings.Contains(got, "shell line") {
		t.Fatalf("waiting activity carries private detail: %q", got)
	}
	if got := answeredActivity(a, "approved"); strings.Contains(got, secret) || !strings.HasPrefix(got, "You approved: ") {
		t.Fatalf("answer activity carries private detail: %q", got)
	}
	n := &Agent{approvals: map[string]Approval{"m1": {ID: "m1", Plugin: "machine-access", Kind: "exec", Private: true, Summary: a.Summary}}}
	for _, r := range n.panelRunning(Status{}) {
		if strings.Contains(r.Title+r.Detail, secret) {
			t.Fatalf("panel running list carries private detail: %+v", r)
		}
	}
	plain := approvalFromEvent(map[string]any{"kind": "exec", "summary": "run echo hi"})
	if plain.Private || waitingActivity(plain) != "Your agent is waiting for you: run echo hi" ||
		answeredActivity(plain, "denied") != "You denied: run echo hi" {
		t.Fatalf("an ordinary approval reads as before: %+v %q", plain, waitingActivity(plain))
	}
}
