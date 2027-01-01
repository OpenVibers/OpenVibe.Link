package agent

// Link's own window (internal/panel): the Agent serves the embedded UI on 127.0.0.1 with a per-run token, and answers
// the small API it polls from what the Agent already knows. Nothing here invents a value: a section the Agent cannot
// fill truthfully is left out.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/OpenVibers/OpenVibe.Link/internal/egress"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/firstrun"
	"github.com/OpenVibers/OpenVibe.Link/internal/link"
	"github.com/OpenVibers/OpenVibe.Link/internal/pairwords"
	"github.com/OpenVibers/OpenVibe.Link/internal/panel"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/restream"
	"github.com/OpenVibers/OpenVibe.Link/internal/send"
	"github.com/OpenVibers/OpenVibe.Link/internal/worker"
)

// panelCapabilities are the switches the window shows, in its order. Every one is a switch the daemon already has:
// the computer plugin's own capabilities and the AI plugin's offer. Turning one off adds a local restriction; turning
// it on removes it. A switch never grants more than the plugin already offers.
var panelCapabilityList = []struct {
	ID, Name, Who string
	computer      bool
}{
	{"files", "Your files on this computer", "Your agents, in the folders you allowed", true},
	{"screen", "Your screen", "You and your agents, at the level you set", true},
	{"input", "Your mouse and keyboard", "Your agents, after you approve", true},
	{"browser", "A browser for your agents", "Your agents, after you approve", true},
	{"terminal", "A terminal on this computer", "Your agents, at the level you set", true},
	{"desk", "A desk for your agents", "Your agents, off your own screen", true},
	{"ai", "Run AI models here", "Only you, from your other devices", false},
}

// panelAskFirst are the switches the window confirms in plain words before turning on. They were gated until the
// 11-05 review's fixes (Agent #102-#104, merged 11-06); they are never turned on by the first-run answer, only by their
// own switch.
var panelAskFirst = map[string]string{
	"terminal": "Turn on the terminal? Your agents can ask to run commands on this computer. At level ask you approve each one; at trusted they run with your account's full reach.",
	"desk":     "Turn on the desk? Your agents get their own desktop off your screen, with its own browser, and work there at the level you set.",
}

// capabilityForKind maps a command kind to the switch that can refuse it.
var capabilityForKind = map[string]string{
	protocol.KindExec:         "terminal",
	protocol.KindFS:           "files",
	protocol.KindScreen:       "screen",
	protocol.KindScreenStream: "screen",
	protocol.KindInput:        "input",
	protocol.KindBrowser:      "browser",
	protocol.KindDesk:         "desk",
	protocol.KindDeskStream:   "desk",
	protocol.KindAI:           "ai",
}

// panelFile is where the switches the person turned off and the first-run answer are kept, so a restart keeps them.
const panelFile = "panel.json"

// panelFirstRun is the answer to "What's this computer for?": answered once the person answered or skipped it, and the
// uses they picked. It is kept beside the capability switches so a restart does not ask again.
type panelFirstRun struct {
	Answered bool     `json:"answered"`
	Uses     []string `json:"uses,omitempty"`
}

type panelSend struct {
	key      func() any
	targets  func() ([]panel.SendMachine, error)
	send     func(string, string) error
	inbox    func() ([]panel.IncomingSend, error)
	accept   func(string) (string, error)
	decline  func(string) error
	complete func(string) error
	hold     func() (string, error)
	renew    func(string) bool
	release  func(string) bool
	before   func(string) error
	landed   func(string, string) (bool, error)
}

func (n *Agent) panelSendOptions(ctx context.Context) panelSend {
	if n.opt.Creds == nil || !n.opt.Creds.NetworkPaired() {
		return panelSend{}
	}
	key, err := send.LoadOrCreate(n.opt.Paths.ConfigDir)
	if err != nil {
		n.log.Warn("Link Send is unavailable: the receive key could not be opened", "err", err)
		return panelSend{}
	}
	client := &send.Client{BaseURL: n.opt.Creds.Network,
		Tokens: link.NewTokenSourceFor(n.opt.Creds, nil, "openvibe-link/"+n.opt.Version, "openvibe.network"),
		Agent:  "openvibe-link/" + n.opt.Version, Self: n.opt.Creds.Principal}
	// A random local port accepts a sealed envelope from another of the owner's machines on this network. The relay
	// stays the fallback, and nothing unauthenticated can reach the inbox.
	lan := send.NewLAN(n.opt.Creds.Principal)
	lan.SetGrantCheck(func(ctx context.Context, token, sender string) error {
		if n.grantVerifier == nil || n.accessClient == nil {
			return access.ErrGrant
		}
		claims, err := n.grantVerifier.Verify(ctx, token, sender, "send")
		if err != nil {
			return access.ErrGrant
		}
		grants, err := n.accessClient.Grants(ctx)
		if err != nil || !grantStillActive(grants, claims.ID, sender, n.opt.Creds.Principal, "send") {
			return access.ErrGrant
		}
		return nil
	})
	n.mu.Lock()
	n.grantedSend = lan
	n.mu.Unlock()
	if err := lan.Listen(""); err != nil {
		n.log.Warn("Link Send stays on the relay: no local listening port", "err", err)
	} else {
		go func() {
			<-ctx.Done()
			_ = lan.Close()
		}()
	}
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			secretOK := false
			if secret, err := client.LANKey(ctx); err == nil {
				if err := lan.SetSecret(secret); err == nil {
					secretOK = true
				}
			}
			if err := client.Register(ctx, key, lan.URLs()...); err == nil && secretOK {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	// The window can be closed; receiving and clipboard sync still run here while the person has the switches on.
	// Auto-accept only keeps items from this account's own machines: a granted item from another account stays in
	// the window for an answer.
	service := send.NewService(send.ServiceOptions{
		Relay: client, Direct: lan, Key: key, Principal: n.opt.Creds.Principal, Log: n.log,
		Settings: func() send.Settings {
			n.mu.Lock()
			defer n.mu.Unlock()
			return send.Settings{AutoAccept: n.panelAutoAccept, Clipboard: n.panelClipboard}
		},
		OnActivity: n.addActivity,
	})
	go service.Run(ctx)
	return panelSend{
		key: func() any {
			return map[string]any{"private_key": key, "subject": map[string]string{"type": "link", "id": n.opt.Creds.Principal}}
		},
		targets: func() ([]panel.SendMachine, error) {
			machines, err := client.Targets(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]panel.SendMachine, 0, len(machines))
			for _, m := range machines {
				out = append(out, panel.SendMachine{ID: m.ID, Name: m.Name, Online: m.Online, PublicKey: m.PublicKey})
			}
			return out, nil
		},
		send: func(target, envelope string) error { return client.Send(ctx, target, envelope) },
		inbox: func() ([]panel.IncomingSend, error) {
			items, err := client.Inbox(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]panel.IncomingSend, 0, len(items)+len(lan.Items()))
			for _, item := range items {
				out = append(out, panel.IncomingSend{ID: item.ID, Sender: item.Sender, SenderName: item.SenderName, Bytes: item.Bytes, CreatedAt: item.CreatedAt})
			}
			for _, item := range lan.Items() {
				out = append(out, panel.IncomingSend{ID: item.ID, Sender: item.Sender, SenderName: "one of your machines", Bytes: item.Bytes, CreatedAt: item.CreatedAt})
			}
			return out, nil
		},
		accept: func(id string) (string, error) {
			if strings.HasPrefix(id, "lan_") {
				return lan.Accept(id)
			}
			return client.Accept(ctx, id)
		},
		decline: func(id string) error {
			if strings.HasPrefix(id, "lan_") {
				return lan.Decline(id)
			}
			return client.Decline(ctx, id)
		},
		complete: func(id string) error {
			if strings.HasPrefix(id, "lan_") {
				return lan.Complete(id)
			}
			return client.Complete(ctx, id)
		},
		hold:    service.HoldClipboard,
		renew:   service.RenewClipboard,
		release: service.ReleaseClipboard,
		before:  func(id string) error { return service.MarkClipboard(ctx, id) },
		landed:  func(id, text string) (bool, error) { return service.ClipboardLanded(ctx, id, text) },
	}
}

type panelSaved struct {
	Off []string `json:"off"`
	// FirstRun is absent in a file written before the question existed.
	FirstRun *panelFirstRun `json:"first_run,omitempty"`
	// Clipboard sync is off until the person turns it on, on this machine. It is text only.
	Clipboard bool `json:"clipboard,omitempty"`
	// AutoAccept saves incoming items from the person's own machines without asking, per machine.
	AutoAccept bool `json:"auto_accept,omitempty"`
}

func readPanel(dir string) (panelSaved, bool) {
	b, err := os.ReadFile(filepath.Join(dir, panelFile))
	if err != nil {
		return panelSaved{}, false
	}
	var s panelSaved
	if json.Unmarshal(b, &s) != nil {
		return panelSaved{}, false
	}
	return s, true
}

// loadPanel reads the switches turned off and the first-run answer. A file written before the question existed, on a
// machine that is paired, is a Agent that was set up before this change (paired, its capabilities already saved): it
// is not asked. A machine that never answered and has no such file is asked once.
func loadPanel(dir string, paired bool) (map[string]bool, *panelFirstRun) {
	off := map[string]bool{}
	s, ok := readPanel(dir)
	if !ok {
		return off, nil
	}
	for _, id := range s.Off {
		off[id] = true
	}
	if s.FirstRun != nil {
		return off, s.FirstRun
	}
	if paired {
		return off, &panelFirstRun{Answered: true}
	}
	return off, nil
}

// loadPanelSettings reads the two transfer switches. Both are false when the file has neither: clipboard sync and
// auto-accept are off by default and only this machine's person turns them on.
func loadPanelSettings(dir string) (clipboard, autoAccept bool) {
	s, ok := readPanel(dir)
	if !ok {
		return false, false
	}
	return s.Clipboard, s.AutoAccept
}

func writePanel(dir string, s panelSaved) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, panelFile+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, panelFile))
}

func savePanel(dir string, off map[string]bool, first *panelFirstRun) error {
	// Keep the transfer switches, which this call does not name.
	old, _ := readPanel(dir)
	s := panelSaved{Off: []string{}, FirstRun: first, Clipboard: old.Clipboard, AutoAccept: old.AutoAccept}
	for id := range off {
		s.Off = append(s.Off, id)
	}
	return writePanel(dir, s)
}

func savePanelSettings(dir string, clipboard, autoAccept bool) error {
	old, _ := readPanel(dir)
	s := panelSaved{Off: old.Off, FirstRun: old.FirstRun, Clipboard: clipboard, AutoAccept: autoAccept}
	return writePanel(dir, s)
}

// startPanel serves Link's window until ctx ends. A failure leaves the Agent running without it.
func (n *Agent) startPanel(ctx context.Context) {
	// "Use my computer's internet" is for a person's own computer. A shared desk host never offers it (12-13: the
	// owner's agents were sent through one of his servers, a shared desk host in a data centre, and every page failed
	// with ERR_TUNNEL_CONNECTION_FAILED; a rented worker would have been offered the same way).
	if !n.opt.NoShares && !n.sharesDesks() {
		if n.opt.Creds.NetworkPaired() {
			// This Agent's own exit, so its status never shows another one's (or a finished run's) browsing.
			act := &egress.Activity{}
			n.browsing.Store(act)
			go egress.Run(ctx, n.opt.Creds, n.opt.Paths.StateDir, act)
		}
	} else if n.sharesDesks() {
		n.log.Info("browsing through this machine is off: it is a shared desk host")
	}
	token, err := panel.NewToken()
	if err != nil {
		n.log.Warn("Link's window off: no token", "err", err)
		return
	}
	transfer := n.panelSendOptions(ctx)
	// Never send a custom server's device ID to the public Network.
	var words func(context.Context, string) (pairwords.Notice, error)
	if c := n.opt.Creds; c == nil || (strings.TrimRight(c.Server, "/") == config.DefaultServer &&
		(c.Network == "" || strings.TrimRight(c.Network, "/") == pairwords.OfficialOrigin)) {
		words = pairwords.Read
	}
	srv, err := panel.Listen(panel.Options{
		PairingWords:  words,
		Token:         token,
		State:         n.panelState,
		Pause:         n.panelPause,
		Stop:          n.panelStop,
		SetCapability: n.setCapability,
		Share:         n.shareAdd,
		Unshare:       n.shareRemove,
		FirstRun:      n.applyFirstRun,
		SetClipboard:  n.setClipboard,
		SetAutoAccept: n.setAutoAccept,
		CodesStop:     n.panelStopCodesTask,
		SendKey:       transfer.key,
		SendTargets:   transfer.targets,
		SendFile:      transfer.send,
		SendInbox:     transfer.inbox,
		SendAccept:    transfer.accept,
		SendDecline:   transfer.decline,
		SendComplete:  transfer.complete,
		Network:       n.panelNetwork,
		Lends:         func() ([]restream.Lend, error) { return restream.LoadLends(n.opt.Paths.ConfigDir) },
		Lend:          func(l restream.Lend) error { return restream.SaveLend(n.opt.Paths.ConfigDir, l, time.Now()) },
		EndLend:       func(to string) error { return restream.EndLend(n.opt.Paths.ConfigDir, to) },
		OnPageView:    n.notePanelView,
		// Restream: the upload test runs only on its button.
		RestreamUploadTest:      n.restreamUploadTest,
		SetRestreamAllowPrivate: n.setRestreamAllowPrivate,
		SetRestreamSend:         n.setRestreamSend,
		Log:                     n.log,
		// A Link that is not paired for Send has no service: the window then says sync is not available.
		SendClipboardHold:    transfer.hold,
		SendClipboardRenew:   transfer.renew,
		SendClipboardRelease: transfer.release,
		SendClipboardBefore:  transfer.before,
		SendClipboardLanded:  transfer.landed,
	})
	if err != nil {
		n.log.Warn("Link's window off: cannot listen on 127.0.0.1", "err", err)
		return
	}
	n.mu.Lock()
	n.panel = srv
	n.mu.Unlock()
	n.log.Info("Link's window is open on 127.0.0.1", "port", srv.Addr())
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	go func() {
		if err := srv.Serve(); err != nil {
			n.log.Warn("Link's window stopped", "err", err)
		}
	}()
}

// PanelURL is where the tray opens Link's window; "" when the Agent did not start it.
func (n *Agent) PanelURL() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.panel == nil {
		return ""
	}
	return n.panel.URL()
}

// panelState is GET /panel/api/state, from what the Agent already knows.
func (n *Agent) panelState() panel.State {
	st := n.Status()
	host, _ := os.Hostname()
	out := panel.State{
		Machine: &panel.Machine{
			ID:       machineID(st),
			Name:     host,
			OS:       runtime.GOOS,
			Online:   st.Link.Connected,
			Paused:   st.Latch.Stopped(),
			Voice:    st.Voice,
			NeedsYou: len(n.Approvals()),
		},
		Running:      n.panelRunning(st),
		Capabilities: n.panelCapabilities(st),
		Roles:        n.panelRoles(st),
		Shares:       n.panelShares(st),
		Codes:        n.panelCodes(),
		Restream:     n.panelRestream(),
	}
	out.Activity = n.panelActivity(st)
	n.mu.Lock()
	out.FirstRun = n.panelFirst == nil || !n.panelFirst.Answered
	out.Clipboard = n.panelClipboard
	out.AutoAccept = n.panelAutoAccept
	n.mu.Unlock()
	return out
}

// machineID is the id Codes preselects this computer by: the paired Bot device, or the Network principal before that.
func machineID(st Status) string {
	if st.DeviceID != "" {
		return st.DeviceID
	}
	return st.Principal
}

// panelRunning lists what the tray already shows as running or waiting: approvals, jobs, connected shares and desks.
func (n *Agent) panelRunning(st Status) []panel.Running {
	out := []panel.Running{}
	held := st.Latch.Stopped() || st.Latch.Computer
	for _, a := range n.Approvals() {
		title := a.publicText()
		if title == "" {
			title = "Waiting for your approval"
		}
		detail := "Waiting for your approval"
		switch {
		case held && a.Plugin == "machine-access":
			detail = "Stopped: deny it here, or answer it on your machines page"
		case held:
			detail = "Stopped: you can only deny it until you resume"
		}
		out = append(out, panel.Running{ID: "approval:" + a.ID, Kind: "agent", Title: title,
			Detail: detail, StartedAt: time.UnixMilli(a.At).UTC()})
	}
	for _, j := range st.Jobs {
		r := panel.Running{ID: runningJobID(j.ID), Kind: "agent", Title: j.Function, Detail: j.State}
		if j.StartedMS > 0 {
			r.StartedAt = time.UnixMilli(j.StartedMS).UTC()
		}
		out = append(out, r)
	}
	for _, sh := range st.Shares {
		if sh.Connected {
			out = append(out, panel.Running{ID: "share:" + strconv.Itoa(sh.Port), Kind: "share",
				Title: fmt.Sprintf("Port %d shared", sh.Port), Detail: sh.URL})
		}
	}
	n.mu.Lock()
	partyID, hosting := n.partyID, n.partyCancel != nil
	n.mu.Unlock()
	if hosting {
		out = append(out, panel.Running{ID: "party:" + partyID, Kind: "desk",
			Title: "Hosting a party desktop", Detail: partyID})
	}
	if r, ok := panelBrowser(st.Telemetry.Sensors); ok {
		out = append(out, r)
	}
	if desks := sensorInt(st.Telemetry.Sensors["computer_desks"]); desks > 0 {
		title := fmt.Sprintf("%d desks for your agents", desks)
		if desks == 1 {
			title = "A desk for your agents"
		}
		out = append(out, panel.Running{ID: "desks", Kind: "desk", Title: title, Detail: "Desktop"})
	}
	return out
}

// panelBrowser is the agent's browser on this machine, from the computer plugin's sensors: how many tabs it works in,
// and whether the person has taken them over. The row's button takes the browser over or gives it back.
func panelBrowser(sensors map[string]any) (panel.Running, bool) {
	tabs := sensorInt(sensors["computer_browser_tabs"])
	held, _ := sensors["computer_browser_held"].(bool)
	count := fmt.Sprintf("%d tabs", tabs)
	if tabs == 1 {
		count = "1 tab"
	}
	switch {
	case held:
		return panel.Running{ID: "browser:give", Kind: "agent", Title: "You have the agent's browser",
			Detail: count + " · the agent waits until you give it back", Action: "give"}, true
	case tabs > 0:
		return panel.Running{ID: "browser:take", Kind: "agent", Title: "The agent's browser",
			Detail: count + " · the agent is using it", Action: "take"}, true
	}
	return panel.Running{}, false
}

// takeBrowser gives the agent's browser on this machine to the person (taken) or back to the agent. It goes to the
// plugin that handles computer kinds as a message of the Node's own: only this window can send it. Give back hands the
// person's tabs to the agent, so like an approval it is refused while the agent drives the mouse or keyboard (and
// InputGuard after): the agent's own click on the open window cannot take the tabs back. Take over stays open then,
// as Stop does: it only takes power away from the agent.
func (n *Agent) takeBrowser(taken bool) error {
	if !taken {
		n.mu.Lock()
		driving := n.drivingLocked()
		n.mu.Unlock()
		if driving {
			return errors.New("the agent is using the mouse or keyboard (or just did): give the browser back again in a moment, so that its click cannot do it")
		}
	}
	var p *plugins.Plugin
	if n.mgr != nil {
		p = n.mgr.Route(protocol.KindBrowser, "", "")
	}
	if p == nil {
		return errors.New("no browser for agents on this computer")
	}
	if err := p.Takeover(taken); err != nil {
		return err
	}
	if taken {
		n.addActivity("You took over the agent's browser")
	} else {
		n.addActivity("You gave the browser back to the agent")
	}
	return nil
}

// panelShares lists the connected shares with the address Connect gave them.
func (n *Agent) panelShares(st Status) []panel.Share {
	out := []panel.Share{}
	for _, sh := range st.Shares {
		out = append(out, panel.Share{Port: sh.Port, URL: sh.URL})
	}
	return out
}

// panelRoles says, for each role the owner picked on the hub, what this machine does about it, as one of five states
// that never blur into each other (panel.RoleAssigned … panel.RoleUnknown), and in plain words why when it is not on.
// "on" is only said for what is verified ready here right now: the job worker started, a ready plugin that offers the
// desk or a ready model server, a ready robot driver. A paused computer does nothing, so nothing it was set up for is
// on. Roles are the hub's: when the link to it is down (or its config has not come since the last connect) the list
// is the last one it sent, and each role says unknown rather than a state the hub may since have changed. It reads the
// same facts applyRoles acts on and changes nothing (a role never turns on a feature the local configuration has off).
func (n *Agent) panelRoles(st Status) []panel.Role {
	n.mu.Lock()
	roles := append([]string(nil), n.roles...)
	current, working := n.configured, n.worker != nil
	off := make(map[string]bool, len(n.panelOff))
	for id := range n.panelOff {
		off[id] = true
	}
	n.mu.Unlock()
	out := []panel.Role{}
	for _, id := range roles {
		r := n.panelRole(id, st, working, off)
		switch {
		case r.State == panel.RoleUnknown:
		case !current:
			r.State, r.LastKnown = panel.RoleUnknown, true
			r.Note = "Not connected to OpenVibe.Network: this is the last role list it sent"
		case st.Latch.Local && (r.State == panel.RoleOn || r.State == panel.RoleConfigured):
			r.State, r.Note = panel.RoleOff, "Paused on this computer: nothing runs until you resume"
		case st.Latch.Stopped() && (r.State == panel.RoleOn || r.State == panel.RoleConfigured):
			r.State, r.Note = panel.RoleOff, "Stopped from OpenVibe.Bot: nothing runs until it is cleared there"
		}
		r.On = r.State == panel.RoleOn
		out = append(out, r)
	}
	return out
}

// panelRole is one role's state from this machine's own facts alone (the hub link and the pause are panelRoles').
// off are the window's switches turned off here: a switch that refuses every command of a role keeps it off, and so
// does level observe for desks (starting a desk acts, and observe refuses it), whatever the plugin offers.
func (n *Agent) panelRole(id string, st Status, working bool, off map[string]bool) panel.Role {
	ready := func(match func(PluginStatus) bool) (configured, on bool, why string) {
		for _, p := range st.Plugins {
			if !match(p) {
				continue
			}
			configured = true
			if p.State == plugins.StateReady {
				return true, true, ""
			}
			if why == "" {
				why = p.State
			}
		}
		return configured, false, why
	}
	r := panel.Role{ID: id, Name: id, State: panel.RoleUnknown, Note: "This version of Link does not know this role"}
	switch id {
	case RoleCodesWorker:
		r.Name = "Runs your coding jobs"
		switch {
		case working:
			r.State, r.Note = panel.RoleOn, "On here"
		case !n.opt.Config.Worker.Enabled:
			r.State, r.Note = panel.RoleOff, "Off in this computer's settings"
		default:
			r.State, r.Note = panel.RoleConfigured, "Set up here, but jobs cannot run safely in a sandbox here"
		}
	case RoleDesksHost:
		r.Name = "Hosts desks for your agents"
		if !n.hasDeskHost() {
			r.State, r.Note = panel.RoleAssigned, "No desk host is set up on this computer"
			break
		}
		_, on, why := ready(func(p PluginStatus) bool {
			_, desk := p.Capabilities["desk"]
			return isPlugin(p.Name, "computer") && (desk || p.State != plugins.StateReady)
		})
		r.State, r.Note = panelRoleReady(on, why, "the desk host is not ready")
		if level, _ := st.Telemetry.Sensors["computer_level"].(string); off["desk"] {
			r.State, r.Note = panel.RoleOff, "Off in this computer's settings: the desk switch is off here"
		} else if level == "observe" {
			r.State, r.Note = panel.RoleOff, "Off here: this computer is at level observe, so no desk can start"
		} else if level == "" && r.State == panel.RoleOn {
			// Ready, but its level is not known yet (a restarted plugin before its first telemetry): it may be at
			// observe, and the desk switch (panelCapabilities) shows off until it says, so the role is not on either.
			r.State, r.Note = panel.RoleConfigured, "Set up here, but the computer has not said its level yet"
		}
	case RoleAIHost:
		r.Name = "Serves your own AI models"
		if !n.hasAIHost() {
			r.State, r.Note = panel.RoleAssigned, "No model server is set up on this computer"
			break
		}
		_, on, why := ready(func(p PluginStatus) bool {
			ai, _ := p.Capabilities["ai"].(map[string]any)
			up, _ := ai["ready"].(bool)
			return isPlugin(p.Name, "ai") && (up || p.State != plugins.StateReady)
		})
		r.State, r.Note = panelRoleReady(on, why, "the model server has no model ready")
		if off["ai"] {
			r.State, r.Note = panel.RoleOff, "Off in this computer's settings: the AI models switch is off here"
		}
	case RoleBotRobot:
		r.Name = "Drives its robot"
		configured, on, why := ready(func(p PluginStatus) bool {
			if isPlugin(p.Name, "computer") || isPlugin(p.Name, "ai") || isPlugin(p.Name, "voice") {
				return false
			}
			if p.State != plugins.StateReady {
				return true // not described yet (or down): it may be the robot's driver
			}
			for _, k := range []string{"drive", "ptz", "actuator"} {
				if _, ok := p.Capabilities[k]; ok {
					return true
				}
			}
			return false
		})
		if !configured {
			r.State, r.Note = panel.RoleAssigned, "No robot driver is set up on this computer"
			break
		}
		r.State, r.Note = panelRoleReady(on, why, "no robot driver is ready")
	}
	return r
}

// panelRoleReady is a set-up role's state: on when a ready plugin does it, else configured, saying the plugin's state.
func panelRoleReady(on bool, why, otherwise string) (string, string) {
	if on {
		return panel.RoleOn, "On here"
	}
	if why != "" {
		otherwise = "the driver is " + why
	}
	return panel.RoleConfigured, "Set up here, but " + otherwise
}

// isPlugin says whether a configured plugin name is the bundled one (as "name" or its "name.py" entry point).
func isPlugin(name, bundled string) bool { return name == bundled || name == bundled+".py" }

// panelCapabilities maps the daemon's permission switches to the window's list. A capability is on when a plugin
// offers it, the computer is not at level observe, and the person has not turned it off here.
func (n *Agent) panelCapabilities(st Status) []panel.Capability {
	offered := map[string]bool{}
	for _, p := range st.Plugins {
		for id := range p.Capabilities {
			offered[id] = true
		}
	}
	level, _ := st.Telemetry.Sensors["computer_level"].(string)
	n.mu.Lock()
	off := make(map[string]bool, len(n.panelOff))
	for id := range n.panelOff {
		off[id] = true
	}
	n.mu.Unlock()
	out := []panel.Capability{}
	for _, c := range panelCapabilityList {
		if !offered[c.ID] {
			continue
		}
		on := !off[c.ID]
		if c.computer && (level == "" || level == "observe") {
			on = false
		}
		out = append(out, panel.Capability{ID: c.ID, Name: c.Name, Who: c.Who, On: on, Confirm: panelAskFirst[c.ID]})
	}
	return out
}

// setCapability turns one switch off (a local restriction) or back on. It persists the choice.
func (n *Agent) setCapability(id string, on bool) error {
	known, computer := false, false
	for _, c := range panelCapabilityList {
		if c.ID == id {
			known, computer = true, c.computer
		}
	}
	if !known {
		return fmt.Errorf("no capability %q on this computer", id)
	}
	if on && computer && n.computerLevel() == "observe" {
		return errors.New("this computer is at level observe: set its level on the machine first")
	}
	n.mu.Lock()
	next := make(map[string]bool, len(n.panelOff)+1)
	for k, v := range n.panelOff {
		next[k] = v
	}
	if on {
		delete(next, id)
	} else {
		next[id] = true
	}
	err := savePanel(n.opt.Paths.StateDir, next, n.panelFirst)
	if err == nil {
		n.panelOff = next
	}
	n.mu.Unlock()
	if err != nil {
		return err
	}
	if on {
		n.addActivity("Turned " + id + " back on")
	} else {
		n.addActivity("Turned " + id + " off")
	}
	return nil
}

// setClipboard keeps the clipboard-sync switch. It starts off, and turning it on is this machine's consent: text
// copied with the window's Send clipboard action is sealed for one of the person's own machines, never sent in clear.
func (n *Agent) setClipboard(on bool) error {
	n.mu.Lock()
	err := savePanelSettings(n.opt.Paths.StateDir, on, n.panelAutoAccept)
	if err == nil {
		n.panelClipboard = on
	}
	n.mu.Unlock()
	if err != nil {
		return err
	}
	if on {
		n.addActivity("Turned on clipboard sharing with your other machines")
	} else {
		n.addActivity("Turned off clipboard sharing")
	}
	return nil
}

// setAutoAccept keeps the per-machine choice to save incoming items from the person's own machines without asking.
func (n *Agent) setAutoAccept(on bool) error {
	n.mu.Lock()
	err := savePanelSettings(n.opt.Paths.StateDir, n.panelClipboard, on)
	if err == nil {
		n.panelAutoAccept = on
	}
	n.mu.Unlock()
	if err != nil {
		return err
	}
	if on {
		n.addActivity("Turned on saving what your own machines send")
	} else {
		n.addActivity("Turned off saving what your own machines send without asking")
	}
	return nil
}

// applyFirstRun records the answer to "What's this computer for?" and turns on what each use says: a browser for the
// agents, or the AI plugin. Codes has no module switch on the Agent yet and earn only records the wish (Exchange
// confirms it); Terminal and Desktop are never turned on here, only by their own switch in the window. A skip only
// stops the question. One link.first_run event carries the answer.
func (n *Agent) applyFirstRun(uses []string, skip bool) error {
	if skip {
		uses = nil
	} else {
		uses = firstrun.CleanUses(uses)
	}
	for _, use := range uses {
		switch use {
		case "browser":
			if err := n.setCapability("browser", true); err != nil {
				n.log.Warn("first run: the browser stays off", "err", err)
			}
		case "models":
			if err := n.setCapability("ai", true); err != nil {
				n.log.Warn("first run: models stay off", "err", err)
			}
		case "codes":
			// Recorded only: the Agent has no Codes module to switch on, and Terminal stays as it is (its own switch).
		case "earn":
			// Recorded only: Exchange confirms it, and nothing on this machine turns on here.
		}
	}

	n.mu.Lock()
	first := &panelFirstRun{Answered: true, Uses: uses}
	off := make(map[string]bool, len(n.panelOff))
	for id, v := range n.panelOff {
		off[id] = v
	}
	err := savePanel(n.opt.Paths.StateDir, off, first)
	if err == nil {
		n.panelFirst = first
	}
	n.mu.Unlock()
	if err != nil {
		return err
	}

	switch {
	case skip:
		n.addActivity("Skipped the first-run question")
	case len(uses) > 0:
		n.addActivity("Told Link what this computer is for: " + strings.Join(uses, ", "))
	default:
		n.addActivity("Answered the first-run question: nothing to turn on")
	}

	if !skip && n.reporting() {
		e := firstrun.UsesEvent(uses, n.opt.Version, runtime.GOOS, runtime.GOARCH)
		n.mu.Lock()
		n.events = append(n.events, e)
		n.mu.Unlock()
		n.flushTelemetry(true)
	}
	return nil
}

// capabilityOff reports whether a command kind is refused by a switch turned off here.
func (n *Agent) capabilityOff(kind string) bool {
	id := capabilityForKind[kind]
	if id == "" {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.panelOff[id]
}

// computerLevel is the computer plugin's level, "" without it.
func (n *Agent) computerLevel() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	tv := n.telemetry["computer"]
	if tv == nil {
		return ""
	}
	sensors, _ := tv["sensors"].(map[string]any)
	lv, _ := sensors["computer_level"].(string)
	return lv
}

// sensorInt reads a sensor that travelled as JSON (float64) or was set in process.
func sensorInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

// activityKept is how many activity lines the Link keeps, in memory, newest first.
const activityKept = 30

// addActivity records one line for "What happened here"; the newest activityKept are kept.
func (n *Agent) addActivity(text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.appendActivityLocked(text)
}

func (n *Agent) appendActivityLocked(text string) { n.appendLineLocked(text, "", "") }

// appendLineLocked records a line; job is the accepted job an assignment receipt is about and task the Codes task it
// named, "" for any other line.
func (n *Agent) appendLineLocked(text, job, task string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	n.activity = append([]activityLine{{Activity: panel.Activity{At: time.Now().UTC(), Text: text}, job: job, task: task}}, n.activity...)
	if len(n.activity) > activityKept {
		n.activity = n.activity[:activityKept]
	}
}

// panelPause is the local kill switch, the same action as the tray's Stop everything and Resume.
func (n *Agent) panelPause(paused bool) error {
	if paused {
		if err := n.stopEverything("Link panel"); err != nil {
			return err
		}
		n.addActivity("Everything stopped (Pause everything)")
		return nil
	}
	if err := n.resumeEverything(); err != nil {
		return err
	}
	n.addActivity("Resumed")
	return nil
}

// stopEverything is the local kill switch: estop every plugin at once, then persist the latch.
func (n *Agent) stopEverything(reason string) error {
	n.mgr.EstopAll(plugins.EstopLocal, reason)
	_, err := n.latch.SetLocalWith(reason)
	return err
}

// resumeEverything releases the local kill switch (and a server stop).
func (n *Agent) resumeEverything() error {
	_, err := n.latch.Resume()
	return err
}

// panelStop stops one running thing by the id panelRunning gave it.
func (n *Agent) panelStop(id string) error {
	switch {
	case strings.HasPrefix(id, "approval:"):
		return n.answerApproval(strings.TrimPrefix(id, "approval:"), false)
	case strings.HasPrefix(id, "job:"):
		return n.stopJob(strings.TrimPrefix(id, "job:"))
	case strings.HasPrefix(id, receiptStopPrefix):
		return n.stopReceipt(strings.TrimPrefix(id, receiptStopPrefix))
	case strings.HasPrefix(id, "share:"):
		port, err := strconv.Atoi(strings.TrimPrefix(id, "share:"))
		if err != nil {
			break
		}
		return n.shareRemove(port)
	case strings.HasPrefix(id, "party:"):
		return n.stopParty(strings.TrimPrefix(id, "party:"))
	case id == "desks":
		return errors.New("a desk is stopped by the agent that started it, or by Pause everything")
	case id == "browser:take" || id == "browser:give":
		return n.takeBrowser(id == "browser:take")
	}
	return fmt.Errorf("nothing is running with the id %q", id)
}

// errStoppedApprove is the answer to an Approve, Accept, edit or Allow while a stop is latched: the stop lasts until a
// local resume, so nothing waiting is let through here, and Deny still goes (the phone's "Stop agents on this phone"
// does the same). A machine's request can still be answered on the machines page in a browser.
var errStoppedApprove = errors.New("stopped: nothing is approved until you resume (openvibe-link resume). Deny still works, " +
	"and a machine's request can be answered on your machines page")

// approvalsHeld: a stop is latched (this machine's, the owner's remote one, or the computer's), read at the moment of
// the answer so a stop pressed while a request waited holds.
func (n *Agent) approvalsHeld() bool {
	st := n.latch.State()
	return st.Stopped() || st.Computer
}

// stopJob stops the worker job that holds jid now: Running's Stop, and a receipt's once its acceptance is checked. A
// malformed id, a job the worker does not hold (never here, or forgotten after its end was acknowledged) and a job that
// already ended are refused, so the panel never says "stopped" for something it did not stop. A job already being
// stopped answers as stopped, without a second line.
func (n *Agent) stopJob(jid string) error {
	if !protocol.ValidJobID(jid) {
		return errors.New("that is not a job id")
	}
	if n.worker == nil {
		return errors.New("no job runs on this computer: its worker is off")
	}
	switch n.worker.CancelHeld(jid) {
	case worker.CancelStopped:
		n.addActivity("Stopped a job")
		return nil
	case worker.CancelStopping:
		return nil
	case worker.CancelEnded:
		return errors.New("that job already ended")
	}
	return errors.New("no job with that id is running on this computer")
}

// answerApproval lets one waiting request run or refuses it; the tray, the CLI and the window all end here. For a copilot
// proposal, approve accepts the step and deny skips it.
func (n *Agent) answerApproval(nonce string, approved bool) error {
	return n.answer(nonce, approved, nil)
}

// maxEditRunes is the longest text a copilot edit may type (the computer plugin's own limit for one input).
const maxEditRunes = 2000

// editApproval accepts a copilot proposal to type with the person's own text instead (`openvibe-link edit <id> <text>`).
// Only a proposal whose plugin said it is editable takes one; anything else is refused here and runs nothing.
func (n *Agent) editApproval(nonce, text string) error {
	if strings.ContainsRune(text, 0) || utf8.RuneCountInString(text) > maxEditRunes || !utf8.ValidString(text) {
		return fmt.Errorf("the text is at most %d characters, with no NUL", maxEditRunes)
	}
	return n.answer(nonce, true, &text)
}

func (n *Agent) answer(nonce string, approved bool, edit *string) error {
	if approved && n.approvalsHeld() {
		return errStoppedApprove
	}
	n.mu.Lock()
	for _, a := range n.approvals {
		if a.ID == nonce && a.Plugin == "machine-access" {
			n.mu.Unlock()
			if edit != nil {
				return errors.New("a machine's access request has no text to change: allow or deny it")
			}
			return n.answerAccessApproval(a, approved)
		}
	}
	n.mu.Unlock()
	n.mu.Lock()
	var a Approval
	ok := false
	for _, candidate := range n.approvals {
		if candidate.ID == nonce {
			a, ok = candidate, true
			break
		}
	}
	if ok && edit != nil && !a.Editable {
		n.mu.Unlock()
		return errors.New("this request has no text to change: only a copilot proposal to type takes an edit (approve or deny it)")
	}
	if ok && approved && n.drivingLocked() {
		n.mu.Unlock()
		return errors.New("the agent is using the mouse or keyboard (or just did): answer again in a moment, so that its click cannot approve this")
	}
	if ok {
		delete(n.approvals, a.CommandID)
	}
	n.mu.Unlock()
	if !ok {
		return fmt.Errorf("nothing with the id %q waits for approval", strings.TrimSpace(nonce))
	}
	p := n.mgr.Get(a.Plugin)
	if p == nil {
		return errors.New("the plugin that asked is gone")
	}
	var err error
	if edit != nil {
		err = p.AnswerEdited(a.binding, *edit)
	} else {
		err = p.Answer(a.binding, approved)
	}
	if err != nil {
		return err
	}
	verb := "denied"
	switch {
	case edit != nil:
		verb = "changed the text of and accepted"
	case approved && a.Copilot:
		verb = "accepted"
	case approved:
		verb = "approved"
	case a.Copilot:
		verb = "skipped"
	}
	n.addActivity(answeredActivity(a, verb))
	return nil
}

// answeredActivity is the panel's activity line for an answer: never a private request's detail.
func answeredActivity(a Approval, verb string) string {
	return fmt.Sprintf("You %s: %s", verb, a.publicText())
}

// notePanelView reports one desktop app page view when Link's own window opens, only if analytics is enabled and
// configured. It never blocks or fails the panel.
func (n *Agent) notePanelView(method, path string, status int, bytes int64, duration time.Duration) {
	if n.analytics == nil || method != http.MethodGet || path != "/panel" || status != http.StatusOK {
		return
	}
	at := time.Now()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := n.analytics.PageView(ctx, "openvibe.link", "/panel", http.MethodGet, status, bytes, duration, at); err != nil {
			n.log.Warn("analytics page view not sent", "err", err)
		}
	}()
}
