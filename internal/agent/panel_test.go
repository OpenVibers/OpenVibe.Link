//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/connect"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/panel"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
	"github.com/OpenVibers/OpenVibe.Link/internal/worker"
)

func panelTestNode(t *testing.T, paths config.Paths) *Agent {
	t.Helper()
	n, err := New(Options{Config: &config.Config{}, Paths: paths, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		CodesAgents: func() []panel.CodesAgent { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPanelPauseIsTheLocalKillSwitch(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp") // short: the control socket path is limited
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))

	if err := n.panelPause(true); err != nil {
		t.Fatal(err)
	}
	if st := n.latch.State(); !st.Local || !st.Stopped() {
		t.Fatalf("pause did not latch the local stop: %+v", st)
	}
	// The tray's Resume and the window's resume are the same latch.
	if resp := n.control(localctl.Request{Cmd: localctl.CmdResume}); !resp.OK {
		t.Fatal(resp.Error)
	}
	if st := n.latch.State(); st.Local || st.Stopped() {
		t.Fatalf("resume did not clear the local stop: %+v", st)
	}
	// The CLI's stop and the window's pause latch the same thing.
	if resp := n.control(localctl.Request{Cmd: localctl.CmdStop}); !resp.OK {
		t.Fatal(resp.Error)
	}
	if st := n.latch.State(); !st.Local {
		t.Fatalf("openvibe-link stop did not latch: %+v", st)
	}
	if err := n.panelPause(false); err != nil {
		t.Fatal(err)
	}
	if st := n.latch.State(); st.Local {
		t.Fatalf("the window's resume did not clear the CLI's stop: %+v", st)
	}
}

func TestCapabilitySwitchIsARealRestriction(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	paths := config.HomePaths(dir)
	n := panelTestNode(t, paths)

	if err := n.setCapability("files", false); err != nil {
		t.Fatal(err)
	}
	if !n.capabilityOff(protocol.KindFS) {
		t.Fatal("files off does not refuse fs commands")
	}
	if n.capabilityOff(protocol.KindExec) {
		t.Fatal("turning files off also refused exec")
	}
	// It survives a restart.
	n2 := panelTestNode(t, paths)
	if !n2.capabilityOff(protocol.KindFS) {
		t.Fatal("the switch was not kept")
	}
	if err := n2.setCapability("files", true); err != nil {
		t.Fatal(err)
	}
	if n2.capabilityOff(protocol.KindFS) {
		t.Fatal("files on still refuses fs commands")
	}
	// Desktop and Terminal turn off and back on from Link (the 11-05 fixes are in); the window asks first.
	for _, id := range []string{"terminal", "desk"} {
		if err := n2.setCapability(id, false); err != nil {
			t.Fatal(err)
		}
		if err := n2.setCapability(id, true); err != nil {
			t.Fatalf("%s on: %v", id, err)
		}
	}
	if n2.capabilityOff(protocol.KindExec) || n2.capabilityOff(protocol.KindDesk) {
		t.Fatal("terminal or desk still refused after turning them on")
	}
	offer := Status{Plugins: []PluginStatus{{Capabilities: map[string]any{"terminal": true, "desk": true, "files": true}}}}
	for _, c := range n2.panelCapabilities(offer) {
		if (c.ID == "terminal" || c.ID == "desk") != (c.Confirm != "") {
			t.Fatalf("%s: confirm %q", c.ID, c.Confirm)
		}
	}
	if err := n2.setCapability("nope", true); err == nil {
		t.Fatal("an unknown capability was accepted")
	}
}

func TestMachineIDIsThePairedDevice(t *testing.T) {
	if got := machineID(Status{DeviceID: "dev_1", Principal: "lnk_1"}); got != "dev_1" {
		t.Fatalf("device id: %q", got)
	}
	if got := machineID(Status{Principal: "lnk_1"}); got != "lnk_1" {
		t.Fatalf("principal: %q", got)
	}
}

func TestPanelStateComesFromTheNode(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))
	n.codesAgents.fn = func() []panel.CodesAgent {
		return []panel.CodesAgent{{ID: "codex", Name: "Codex", State: "signin", Hint: "codex login"}}
	}
	if err := n.panelPause(true); err != nil {
		t.Fatal(err)
	}
	st := n.panelState()
	if st.Machine == nil || st.Machine.Name == "" || !st.Machine.Paused {
		t.Fatalf("machine: %+v", st.Machine)
	}
	if st.Codes == nil || len(st.Codes.Agents) != 1 || st.Codes.Agents[0].Hint != "codex login" {
		t.Fatalf("codes: %+v", st.Codes)
	}
	if len(st.Activity) == 0 || !strings.Contains(st.Activity[0].Text, "stopped") {
		t.Fatalf("activity: %+v", st.Activity)
	}
	// It round-trips as the contract's JSON, with no device or GPU invented.
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{`"devices"`, `"gpu"`, `"earnings_today"`} {
		if strings.Contains(string(b), absent) {
			t.Fatalf("%s was invented: %s", absent, b)
		}
	}
}

// The window shows each role the owner picked on the hub as one of five distinct states, and says "on" only for what
// is verified ready here now: an assigned role with nothing set up here, a set-up driver that is not ready, a paused
// computer and a role list the hub may since have changed each say so instead of claiming the role is on.
func TestPanelStateShowsTheRolesAndWhetherTheyAreOnHere(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))
	if roles := n.panelState().Roles; len(roles) != 0 {
		t.Fatalf("roles shown before the hub sent any: %+v", roles)
	}
	desk := config.PluginConfig{Name: "computer", Config: map[string]any{"allow_desk": true}}
	ai := config.PluginConfig{Name: "ai"}
	robot := config.PluginConfig{Name: "dryrun"}
	computerReady := PluginStatus{Name: "computer", State: plugins.StateReady, Capabilities: map[string]any{"desk": map[string]any{}}}
	computerNoDesk := PluginStatus{Name: "computer", State: plugins.StateReady, Capabilities: map[string]any{"files": true}}
	aiReady := PluginStatus{Name: "ai", State: plugins.StateReady, Capabilities: map[string]any{"ai": map[string]any{"ready": true}}}
	aiNoModel := PluginStatus{Name: "ai", State: plugins.StateReady, Capabilities: map[string]any{"ai": map[string]any{"ready": false}}}
	robotReady := PluginStatus{Name: "dryrun", State: plugins.StateReady, Capabilities: map[string]any{"drive": map[string]any{}}}
	robotDown := PluginStatus{Name: "dryrun", State: plugins.StateDown}
	paused := safety.LatchState{Local: true}

	type role struct{ state, note string }
	cases := []struct {
		name     string
		role     string
		cfg      []config.PluginConfig
		worker   string // "", "enabled", "running"
		plugins  []PluginStatus
		latch    safety.LatchState
		offline  bool
		want     role
		lastKnow bool
	}{
		{name: "worker off in the settings", role: RoleCodesWorker, want: role{"off", "Off in this computer's settings"}},
		{name: "worker set up but no sandbox", role: RoleCodesWorker, worker: "enabled",
			want: role{"configured", "Set up here, but jobs cannot run safely in a sandbox here"}},
		{name: "worker running", role: RoleCodesWorker, worker: "running", want: role{"on", "On here"}},
		{name: "worker running, paused", role: RoleCodesWorker, worker: "running", latch: paused,
			want: role{"off", "Paused on this computer: nothing runs until you resume"}},
		{name: "desks: no desk host", role: RoleDesksHost, want: role{"assigned", "No desk host is set up on this computer"}},
		{name: "desks: the computer plugin is starting", role: RoleDesksHost, cfg: []config.PluginConfig{desk},
			plugins: []PluginStatus{{Name: "computer", State: plugins.StateStarting}},
			want:    role{"configured", "Set up here, but the driver is starting"}},
		{name: "desks: no plugin running at all", role: RoleDesksHost, cfg: []config.PluginConfig{desk},
			want: role{"configured", "Set up here, but the desk host is not ready"}},
		{name: "desks: ready without desks", role: RoleDesksHost, cfg: []config.PluginConfig{desk}, plugins: []PluginStatus{computerNoDesk},
			want: role{"configured", "Set up here, but the desk host is not ready"}},
		{name: "desks: ready with desks", role: RoleDesksHost, cfg: []config.PluginConfig{desk}, plugins: []PluginStatus{computerReady},
			want: role{"on", "On here"}},
		{name: "desks: ready, paused", role: RoleDesksHost, cfg: []config.PluginConfig{desk}, plugins: []PluginStatus{computerReady}, latch: paused,
			want: role{"off", "Paused on this computer: nothing runs until you resume"}},
		{name: "ai: no model server", role: RoleAIHost, want: role{"assigned", "No model server is set up on this computer"}},
		{name: "ai: no model ready", role: RoleAIHost, cfg: []config.PluginConfig{ai}, plugins: []PluginStatus{aiNoModel},
			want: role{"configured", "Set up here, but the model server has no model ready"}},
		{name: "ai: ready", role: RoleAIHost, cfg: []config.PluginConfig{ai}, plugins: []PluginStatus{aiReady}, want: role{"on", "On here"}},
		{name: "robot: no driver", role: RoleBotRobot, want: role{"assigned", "No robot driver is set up on this computer"}},
		{name: "robot: only the computer plugin", role: RoleBotRobot, cfg: []config.PluginConfig{desk}, plugins: []PluginStatus{computerReady},
			want: role{"assigned", "No robot driver is set up on this computer"}},
		{name: "robot: driver down", role: RoleBotRobot, cfg: []config.PluginConfig{robot}, plugins: []PluginStatus{robotDown},
			want: role{"configured", "Set up here, but the driver is down"}},
		{name: "robot: driver ready", role: RoleBotRobot, cfg: []config.PluginConfig{robot}, plugins: []PluginStatus{robotReady},
			want: role{"on", "On here"}},
		{name: "robot: driver ready, paused", role: RoleBotRobot, cfg: []config.PluginConfig{robot}, plugins: []PluginStatus{robotReady}, latch: paused,
			want: role{"off", "Paused on this computer: nothing runs until you resume"}},
		{name: "robot: driver ready, stopped from Bot", role: RoleBotRobot, cfg: []config.PluginConfig{robot}, plugins: []PluginStatus{robotReady},
			latch: safety.LatchState{Remote: true}, want: role{"off", "Stopped from OpenVibe.Bot: nothing runs until it is cleared there"}},
		{name: "robot: nothing set up, paused", role: RoleBotRobot, latch: paused,
			want: role{"assigned", "No robot driver is set up on this computer"}},
		{name: "an unknown role", role: "nope.nope", want: role{"unknown", "This version of Link does not know this role"}},
		{name: "hub link down", role: RoleBotRobot, cfg: []config.PluginConfig{robot}, plugins: []PluginStatus{robotReady}, offline: true,
			want: role{"unknown", "Not connected to OpenVibe.Network: this is the last role list it sent"}, lastKnow: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n.opt.Config.Plugins = c.cfg
			n.opt.Config.Worker.Enabled = c.worker != ""
			var w *worker.Worker
			if c.worker == "running" {
				w = worker.New(n.opt.Config.Worker, func(protocol.Message) {}, n.log)
			}
			n.mu.Lock()
			n.roles, n.configured, n.worker = []string{c.role}, !c.offline, w
			n.mu.Unlock()
			st := n.Status()
			st.Plugins, st.Latch = c.plugins, c.latch
			// The computer plugin has said its level (a desk host's role waits for it: TestPanelDeskRoleWaitsForTheComputersLevel).
			st.Telemetry.Sensors = map[string]any{"computer_level": "ask"}
			got := n.panelRoles(st)
			n.mu.Lock()
			n.worker = nil
			n.mu.Unlock()
			if len(got) != 1 {
				t.Fatalf("roles: %+v", got)
			}
			r := got[0]
			if r.ID != c.role || r.State != c.want.state || r.Note != c.want.note || r.On != (c.want.state == panel.RoleOn) || r.LastKnown != c.lastKnow {
				t.Fatalf("got %+v\nwant state %q note %q last_known %v", r, c.want.state, c.want.note, c.lastKnow)
			}
		})
	}

	// Through the window's own state: the hub's order is kept, the pause and the link are the Agent's real ones.
	n.opt.Config.Plugins, n.opt.Config.Worker.Enabled = []config.PluginConfig{desk}, false
	n.mu.Lock()
	n.roles, n.configured = []string{RoleDesksHost, RoleCodesWorker, RoleBotRobot}, true
	n.mu.Unlock()
	states := func() []string {
		out := []string{}
		for _, r := range n.panelState().Roles {
			out = append(out, r.ID+"="+r.State)
		}
		return out
	}
	// No plugin has described itself in this test: the desk host is set up but not verified ready, so not "on".
	if got, want := states(), []string{"desks.host=configured", "codes.worker=off", "bot.robot=assigned"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("roles: %v, want %v", got, want)
	}
	if err := n.panelPause(true); err != nil {
		t.Fatal(err)
	}
	if got, want := states(), []string{"desks.host=off", "codes.worker=off", "bot.robot=assigned"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paused roles: %v, want %v", got, want)
	}
	if err := n.panelPause(false); err != nil {
		t.Fatal(err)
	}
	// A lost link, and a new one before the hub's config comes, both leave the role list last-known.
	for _, drop := range []func(){func() { n.Disconnected(errors.New("gone")) }, n.Connected} {
		n.mu.Lock()
		n.configured = true
		n.mu.Unlock()
		drop()
		for _, r := range n.panelState().Roles {
			if r.State != panel.RoleUnknown || !r.LastKnown || r.On {
				t.Fatalf("after the link dropped, a role still claims its state: %+v", r)
			}
		}
	}
	// Showing the roles turns nothing on: the worker the local configuration has off stays off.
	n.mu.Lock()
	working := n.worker != nil
	n.mu.Unlock()
	if working {
		t.Fatal("showing the roles started the job worker")
	}
}

// A switch turned off in the window refuses every command of the role it serves, and level observe refuses starting a
// desk: the role says off, never "On here", while the plugin itself is ready and offers it.
func TestPanelRolesFollowTheWindowsSwitchesAndTheLevel(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))
	n.opt.Config.Plugins = []config.PluginConfig{{Name: "computer", Config: map[string]any{"allow_desk": true}}, {Name: "ai"}}
	n.mu.Lock()
	n.roles, n.configured = []string{RoleDesksHost, RoleAIHost}, true
	n.mu.Unlock()
	roles := func(level string) map[string]panel.Role {
		st := n.Status()
		st.Plugins = []PluginStatus{
			{Name: "computer", State: plugins.StateReady, Capabilities: map[string]any{"desk": map[string]any{}}},
			{Name: "ai", State: plugins.StateReady, Capabilities: map[string]any{"ai": map[string]any{"ready": true}}},
		}
		st.Telemetry.Sensors = map[string]any{"computer_level": level}
		out := map[string]panel.Role{}
		for _, r := range n.panelRoles(st) {
			out[r.ID] = r
		}
		return out
	}
	if got := roles("trusted"); got[RoleDesksHost].State != panel.RoleOn || got[RoleAIHost].State != panel.RoleOn {
		t.Fatalf("ready plugins, switches on: %+v", got)
	}
	for _, id := range []string{"desk", "ai"} {
		if err := n.setCapability(id, false); err != nil {
			t.Fatal(err)
		}
	}
	if !n.capabilityOff(protocol.KindDesk) || !n.capabilityOff(protocol.KindAI) {
		t.Fatal("the switches did not refuse their commands")
	}
	got := roles("trusted")
	for id, note := range map[string]string{
		RoleDesksHost: "Off in this computer's settings: the desk switch is off here",
		RoleAIHost:    "Off in this computer's settings: the AI models switch is off here",
	} {
		if r := got[id]; r.State != panel.RoleOff || r.On || r.Note != note {
			t.Errorf("%s with its switch off: %+v, want off %q", id, r, note)
		}
	}
	if err := n.setCapability("desk", true); err != nil {
		t.Fatal(err)
	}
	if r := roles("observe")[RoleDesksHost]; r.State != panel.RoleOff || r.On ||
		r.Note != "Off here: this computer is at level observe, so no desk can start" {
		t.Errorf("desks at level observe: %+v", r)
	}
	if r := roles("ask")[RoleDesksHost]; r.State != panel.RoleOn {
		t.Fatalf("desks at level ask with the switch back on: %+v", r)
	}
}

// The desk role and the window's desk switch say the same thing: a computer plugin that came back ready but has not
// said its level yet (its first telemetry after a restart) may be at level observe, where no desk can start, so the
// desk switch shows off and the role is not "On here" until the level is known.
func TestPanelDeskRoleWaitsForTheComputersLevel(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))
	n.opt.Config.Plugins = []config.PluginConfig{{Name: "computer", Config: map[string]any{"allow_desk": true}}}
	n.mu.Lock()
	n.roles, n.configured = []string{RoleDesksHost}, true
	n.mu.Unlock()
	view := func() (panel.Role, bool) {
		st := n.Status()
		st.Plugins = []PluginStatus{{Name: "computer", State: plugins.StateReady, Capabilities: map[string]any{"desk": map[string]any{}}}}
		deskOn := false
		for _, c := range n.panelCapabilities(st) {
			if c.ID == "desk" {
				deskOn = c.On
			}
		}
		return n.panelRoles(st)[0], deskOn
	}
	n.output(plugins.Output{Plugin: "computer", Kind: plugins.OutTelemetry, Data: map[string]any{"sensors": map[string]any{"computer_level": "ask"}}})
	if r, desk := view(); r.State != panel.RoleOn || !desk {
		t.Fatalf("level ask: role %+v, desk switch on %v", r, desk)
	}
	// The plugin restarts: its last process's frame is retired, and the new one is ready before it reports.
	n.output(plugins.Output{Plugin: "computer", Kind: plugins.OutState, Data: map[string]any{"state": plugins.StateStarting}})
	r, desk := view()
	if desk {
		t.Fatal("the desk switch says on with the level not known")
	}
	if r.State == panel.RoleOn || r.On || r.State != panel.RoleConfigured ||
		r.Note != "Set up here, but the computer has not said its level yet" {
		t.Fatalf("level not known yet: the desk role says %+v, want configured, not on", r)
	}
	n.output(plugins.Output{Plugin: "computer", Kind: plugins.OutTelemetry, Data: map[string]any{"sensors": map[string]any{"computer_level": "observe"}}})
	if r, desk := view(); r.State != panel.RoleOff || desk {
		t.Fatalf("level observe: role %+v, desk switch on %v", r, desk)
	}
}

// configHook is a log handler that runs a function when the Agent logs the config it applied: a point inside
// applyConfig, after the first status and the stop state went out.
type configHook struct{ at func() }

func (h configHook) Enabled(context.Context, slog.Level) bool { return true }
func (h configHook) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "config" && h.at != nil {
		h.at()
	}
	return nil
}
func (h configHook) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h configHook) WithGroup(string) slog.Handler      { return h }

// After a reconnect, the window never shows the last connection's roles as this one's: once the hub's config says
// the link is current, the roles are the ones that config carries (a role removed on the hub while the link was down
// is not shown "On here" while the first status goes out).
func TestPanelRolesAreNeverTheLastConnectionsOnceConfigured(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	var seen []panel.Role
	hook := &configHook{}
	n, err := New(Options{Config: &config.Config{}, Paths: config.HomePaths(dir), Log: slog.New(hook),
		CodesAgents: func() []panel.CodesAgent { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	n.Connected()
	n.applyConfig(protocol.Config{Roles: []string{RoleAIHost}})
	n.Disconnected(errors.New("gone"))
	n.Connected()
	hook.at = func() { seen = n.panelRoles(n.Status()) }
	n.applyConfig(protocol.Config{Roles: []string{RoleCodesWorker}})
	if seen == nil {
		t.Fatal("the config was not logged")
	}
	for _, r := range seen {
		if !r.LastKnown && r.ID != RoleCodesWorker {
			t.Fatalf("during the new connection's config the window showed the last one's role as current: %+v", seen)
		}
	}
}

func TestFirstRunIsShownThenCleared(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	paths := config.HomePaths(dir)
	n := panelTestNode(t, paths)
	if !n.panelState().FirstRun {
		t.Fatal("a new Agent does not ask what the computer is for")
	}
	if err := n.applyFirstRun([]string{"vibe"}, false); err != nil {
		t.Fatal(err)
	}
	if n.panelState().FirstRun {
		t.Fatal("the question is still shown after the answer")
	}
	// The answer is kept, so a restart does not ask again.
	if n2 := panelTestNode(t, paths); n2.panelState().FirstRun {
		t.Fatal("the question is shown again after a restart")
	}
}

func TestFirstRunTurnsOnOnlyWhatEachUseSays(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	paths := config.HomePaths(dir)
	n := panelTestNode(t, paths)
	// The uses must turn browser and models on, and must never turn Terminal or Desktop on.
	for _, id := range []string{"browser", "ai", "terminal", "desk"} {
		if err := n.setCapability(id, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.applyFirstRun([]string{"codes", "browser", "models", "earn", "vibe"}, false); err != nil {
		t.Fatal(err)
	}
	if n.capabilityOff(protocol.KindBrowser) {
		t.Fatal("browser was not turned on")
	}
	if n.capabilityOff(protocol.KindAI) {
		t.Fatal("models were not turned on")
	}
	// Codes and earn record the wish only; an answer never turns Terminal or Desktop on (only their own switch).
	if !n.capabilityOff(protocol.KindExec) {
		t.Fatal("the answer turned Terminal on")
	}
	if !n.capabilityOff(protocol.KindDesk) {
		t.Fatal("the answer turned Desktop on")
	}
	n.mu.Lock()
	uses := append([]string(nil), n.panelFirst.Uses...)
	off := map[string]bool{}
	for id, v := range n.panelOff {
		off[id] = v
	}
	n.mu.Unlock()
	if !reflect.DeepEqual(uses, []string{"codes", "browser", "models", "earn", "vibe"}) {
		t.Fatalf("recorded uses %v", uses)
	}
	for _, id := range []string{"files", "screen", "input"} {
		if off[id] {
			t.Fatalf("the answer turned %s off", id)
		}
	}
	// Everything above survives a restart.
	n2 := panelTestNode(t, paths)
	if n2.panelState().FirstRun {
		t.Fatal("the question came back after a restart")
	}
	if !n2.capabilityOff(protocol.KindExec) || !n2.capabilityOff(protocol.KindDesk) {
		t.Fatal("Terminal or Desktop was turned on after a restart")
	}
	if n2.capabilityOff(protocol.KindBrowser) || n2.capabilityOff(protocol.KindAI) {
		t.Fatal("the browser or models setting was lost after a restart")
	}
}

func TestFirstRunSkipOnlyStopsAsking(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))
	if err := n.setCapability("browser", false); err != nil {
		t.Fatal(err)
	}
	// A skip wins over any uses in the same answer.
	if err := n.applyFirstRun([]string{"browser"}, true); err != nil {
		t.Fatal(err)
	}
	if n.panelState().FirstRun {
		t.Fatal("a skip did not stop the question")
	}
	if !n.capabilityOff(protocol.KindBrowser) {
		t.Fatal("a skip turned the browser on")
	}
	n.mu.Lock()
	uses := n.panelFirst.Uses
	n.mu.Unlock()
	if len(uses) != 0 {
		t.Fatalf("a skip recorded uses: %v", uses)
	}
}

func TestFirstRunIsNotAskedOnAMachineSetUpBeforeIt(t *testing.T) {
	dir := t.TempDir()
	// A panel.json written before the question existed: the switches saved, no first_run. With a pairing, that is a
	// machine already in use, so it is not asked.
	if err := savePanel(dir, map[string]bool{"terminal": true}, nil); err != nil {
		t.Fatal(err)
	}
	off, first := loadPanel(dir, true)
	if first == nil || !first.Answered {
		t.Fatal("a paired machine with its switches already saved is asked")
	}
	if !off["terminal"] {
		t.Fatal("the saved switches were lost")
	}
	// Without a pairing it is a new machine: it is asked.
	if _, first := loadPanel(dir, false); first != nil {
		t.Fatal("an unpaired machine is not asked")
	}
}

func TestPanelURLIsEmptyBeforeRun(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))
	if u := n.PanelURL(); u != "" {
		t.Fatalf("url before Run: %q", u)
	}
	resp := n.control(localctl.Request{Cmd: localctl.CmdPanel})
	if resp.OK || resp.Error == "" {
		t.Fatalf("panel before Run: %+v", resp)
	}
}

func TestShareAddWithoutAMachineIsRefused(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))
	n.shares = newShareSet(context.Background(), dir, connect.Options{})
	if _, err := n.shareAdd(3000); err == nil || !strings.Contains(err.Error(), "not paired") {
		t.Fatalf("share without pairing: %v", err)
	}
}

// The agent's browser is a row of its own: how many tabs it works in, and a Take over button; once the person took it
// over, the same tabs are theirs and the button gives it back. Without a browser for agents, nothing is taken.
func TestPanelShowsTheAgentsBrowserAndWhoHasIt(t *testing.T) {
	if _, ok := panelBrowser(map[string]any{"computer_browser_tabs": float64(0), "computer_browser_held": false}); ok {
		t.Fatal("a row for a browser that is not running")
	}
	r, ok := panelBrowser(map[string]any{"computer_browser_tabs": float64(2), "computer_browser_held": false})
	if !ok || r.ID != "browser:take" || r.Action != "take" || r.Title != "The agent's browser" || !strings.HasPrefix(r.Detail, "2 tabs") {
		t.Fatalf("the agent has it: %+v", r)
	}
	r, ok = panelBrowser(map[string]any{"computer_browser_tabs": float64(1), "computer_browser_held": true})
	if !ok || r.ID != "browser:give" || r.Action != "give" || !strings.HasPrefix(r.Detail, "1 tab ") {
		t.Fatalf("the person has it: %+v", r)
	}
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))
	if err := n.panelStop("browser:take"); err == nil || !strings.Contains(err.Error(), "no browser for agents") {
		t.Fatalf("take over with no computer plugin: %v", err)
	}
}

// Give back hands the person's tabs to the agent, so the agent's own click on the open window must not be able to press
// it: while an input command runs, and for InputGuard after one, it is refused before anything reaches the plugin, as
// an approval is. Take over stays open then: it only takes power away from the agent.
func TestPanelGiveBackWaitsOutTheAgentsMouse(t *testing.T) {
	dir, err := os.MkdirTemp("", "ovp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n := panelTestNode(t, config.HomePaths(dir))
	n.mu.Lock()
	before := len(n.activity)
	n.mu.Unlock()
	n.mu.Lock()
	n.inputEnded = time.Now() // a click just ran
	n.mu.Unlock()
	if err := n.panelStop("browser:give"); err == nil || !strings.Contains(err.Error(), "mouse or keyboard") {
		t.Fatalf("give back right after the agent's click: %v", err)
	}
	if err := n.panelStop("browser:take"); err == nil || strings.Contains(err.Error(), "mouse or keyboard") {
		t.Fatalf("take over is never held off by the agent's input: %v", err)
	}
	n.mu.Lock()
	n.inputs["i1"] = true // an input command in flight, not waiting for approval
	n.inputEnded = time.Now().Add(-InputGuard - time.Second)
	n.mu.Unlock()
	if err := n.panelStop("browser:give"); err == nil || !strings.Contains(err.Error(), "mouse or keyboard") {
		t.Fatalf("give back while the agent's input runs: %v", err)
	}
	n.mu.Lock()
	delete(n.inputs, "i1")
	n.mu.Unlock()
	if err := n.panelStop("browser:give"); err == nil || !strings.Contains(err.Error(), "no browser for agents") {
		t.Fatalf("give back once the agent's input is over goes on to the plugin: %v", err)
	}
	n.mu.Lock()
	after := len(n.activity)
	n.mu.Unlock()
	if after != before {
		t.Fatal("a refused give back was recorded as done")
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

func TestVoiceStatusShowsCallWordOrPausedByStop(t *testing.T) {
	ready := PluginStatus{Name: "local-speech", State: plugins.StateReady, Capabilities: map[string]any{"voice": map[string]any{}}}
	faulted := ready
	faulted.State = plugins.StateFaulted
	other := PluginStatus{Name: "voice", State: plugins.StateReady}
	for _, tc := range []struct {
		name               string
		known, on, stopped bool
		word               string
		pp                 []PluginStatus
		want               string
	}{
		{"unknown even if previously enabled", false, true, false, "old", []PluginStatus{ready}, "unavailable"},
		{"disabled", true, false, false, "old", []PluginStatus{ready}, "off"},
		{"disabled even under stop", true, false, true, "old", []PluginStatus{ready}, "off"},
		{"paused even before driver ready", true, true, true, "old", nil, "paused by stop"},
		{"no plugin", true, true, false, "hey desk", nil, "not ready"},
		{"not a voice capability", true, true, false, "hey desk", []PluginStatus{other}, "not ready"},
		{"faulted plugin", true, true, false, "hey desk", []PluginStatus{faulted}, "not ready"},
		{"custom call word", true, true, false, "hey desk", []PluginStatus{ready}, "set to listen for “hey desk”"},
		{"default call word", true, true, false, "", []PluginStatus{ready}, "set to listen for “hey vibe”"},
		{"control character", true, true, false, "test\nword", []PluginStatus{ready}, `set to listen for “test\u000aword”`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := localVoiceLabel(tc.known, tc.on, tc.word, tc.stopped, tc.pp); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	n := panelTestNode(t, config.HomePaths(t.TempDir()))
	n.voiceStatusKnown, n.voiceOn = true, true
	if got := n.panelState().Machine.Voice; got != "not ready" {
		t.Fatalf("panel voice = %q", got)
	}
	if got := n.Status().Voice; got != "not ready" {
		t.Fatalf("local status voice = %q", got)
	}
}
