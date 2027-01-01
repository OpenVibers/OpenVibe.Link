package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/mcp"
	"github.com/OpenVibers/OpenVibe.Link/internal/mono"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
	"github.com/OpenVibers/OpenVibe.Link/internal/video"
)

// The screen stream (screen_stream, contracts 0.182.0): the machine's screen shown live to its owner. Bot mints the
// WHIP URL and publish key of the machine's own private OpenRestream stream and sends them in the start command; the
// computer plugin captures the frames (the same tools as `screen`, at the owner's level) and emits them as video
// with stream "screen"; the core encodes and publishes them on a second WHIP session, apart from a robot's camera.
//
// A stream ends when its time is up, on stop, when the plugin says it ended (or, fed by its frames, its process goes
// down), and at once when the local kill switch or an stop latches; a start is refused while either is latched. One
// stream at a time: a new start replaces it.
const (
	ScreenDefaultSeconds = 600
	ScreenMinSeconds     = 30
	ScreenMaxSeconds     = 1800
	ScreenDefaultFPS     = 2
	ScreenMaxFPS         = 5
	// ScreenNativeFPS is the live screen through ov-desk (Link v0.75): captured through MIT-SHM and encoded as H.264 in
	// one process, about 16 ms of CPU a 1280×800 frame against about 70 for a forked screenshot and ffmpeg.
	ScreenNativeFPS = 15
	// The built-in encoder's picture size when ffmpeg is missing (ffmpeg keeps the frames' own size).
	screenFallbackW, screenFallbackH = 960, 544
)

// screenPublisher is what the status reads: the Go publisher or ov-desk publish (v0.77).
type screenPublisher interface {
	State() string
	Frames() int64
	LastError() string
}

type screenStream struct {
	mu   sync.Mutex
	pub  screenPublisher
	src  video.Source // ov-desk stream's H.264, or the plugin's JPEG frames (*video.JPEGSource)
	from string       // the plugin whose frames feed it
	sid  string       // the plugin's id for it: its "ended" event and (computer plugin of plan item 13) its frames name it
	desk string       // the desk it shows: "" for the person's own screen
	seq  uint64       // its start's place among the screen_stream commands handed to the plugin (screenState.seq)
	// scoped: the plugin's answer said sid_scoped (the computer plugin from plan item 13 on): its frames name their
	// capture and a stop with a sid ends only that one. A frame without a sid is then not this stream's.
	scoped bool
	until  time.Time
	cancel context.CancelFunc
	done   chan struct{}
}

type screenState struct {
	mu  sync.Mutex
	cur *screenStream
	// startMu orders the plugin's screen_stream commands with what their answers install: seq numbers every start and
	// stop handed to the plugin, in the order the plugin reads them, and a start is published only while no newer one
	// took effect. Each answer is read on its own goroutine, so without it a private desk's start answered first
	// could install its publisher last, after the plugin had already moved on to the person's own screen.
	startMu sync.Mutex
	seq     uint64
	// effective is the seq of the newest start or stop that took effect: the person's own as it is handed on, another
	// machine's grant's only once the plugin agreed (it refuses one while the person holds a desk from the live
	// screen, and a refused one must not end or unpublish anything). effectiveByMachine: that one was a grant's.
	effective          uint64
	effectiveByMachine bool
	// pending are the starts handed on whose answers are not read yet; lastOK is the newest start the plugin itself
	// said yes to (published or not): a capture older than it was replaced in the plugin.
	pending map[uint64]bool
	lastOK  uint64
	// orphan is an unpublished capture of a plugin that does not say sid_scoped, waiting for its stop: such a plugin
	// ends whatever runs on a stop, so the stop is sent only once no newer start can have replaced it, and never when
	// one did (settleOrphan). A newer start the plugin refused (a stopped private desk) leaves it running.
	orphan *screenOrphan
}

// screenOrphan is a capture that is not published and has not been told to stop yet.
type screenOrphan struct {
	seq       uint64
	byMachine bool
	id        string
	p         *plugins.Plugin
}

// ScreenStatus is the screen stream in `openvibe-link status`.
type ScreenStatus struct {
	State     string `json:"state"`
	Until     string `json:"until,omitempty"`
	Frames    int64  `json:"frames,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

type screenValue struct {
	Action     string `json:"action"`
	WHIPURL    string `json:"whip_url"`
	PublishKey string `json:"publish_key"`
	Seconds    *int   `json:"seconds"`
	FPS        *int   `json:"fps"`
	// Desk is the desk the live screen shows (private or desk-<name>; main or empty: the person's own screen). On take
	// and give it names the desk the person takes over from that live screen, or gives back.
	Desk string `json:"desk"`
}

// screenDesk is a desk name as the plugin and Bot spell it.
var screenDesk = regexp.MustCompile(`^(main|private|desk-[a-z0-9][a-z0-9-]{0,23})$`)

// screenFields are the fields screen_stream reads; any other is refused before anything starts (plan item 13). app is
// read only to refuse it as unsupported, as the computer plugin does (plan 129).
var screenFields = []string{"action", "whip_url", "publish_key", "seconds", "fps", "desk", "app"}

// screenNative is the plugin's answer when ov-desk can show the screen itself: the program, the X display and its
// authority file. The core runs it (`ov-desk stream`) instead of encoding the plugin's JPEG frames.
type screenNative struct {
	Exe        string `json:"exe"`
	Display    string `json:"display"`
	XAuthority string `json:"xauthority"`
}

var displayName = regexp.MustCompile(`^[A-Za-z0-9.-]{0,64}:[0-9]{1,4}(\.[0-9]{1,2})?$`)

// command is ov-desk's argv and environment for this stream, or an error when what the plugin named is not ov-desk
// (an absolute path to an executable file of that name) or not an X display. screen is the local screen setting: only
// with screen.skip_still does ov-desk get -skip-still, and only with screen.encoder vaapi -encoder vaapi (plan 306).
func (s *screenNative) command(fps int, screen config.ScreenConfig) ([]string, []string, error) {
	if s == nil {
		return nil, nil, fmt.Errorf("no native capture")
	}
	if !filepath.IsAbs(s.Exe) || filepath.Base(s.Exe) != "ov-desk" {
		return nil, nil, fmt.Errorf("the native helper must be an absolute path to ov-desk")
	}
	if st, err := os.Stat(s.Exe); err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return nil, nil, fmt.Errorf("ov-desk is not an executable file")
	}
	if !displayName.MatchString(s.Display) {
		return nil, nil, fmt.Errorf("not an X display: %q", s.Display)
	}
	var env []string
	if s.XAuthority != "" {
		if !filepath.IsAbs(s.XAuthority) || len(s.XAuthority) > 4096 {
			return nil, nil, fmt.Errorf("xauthority must be an absolute path")
		}
		env = append(env, "XAUTHORITY="+s.XAuthority)
	}
	argv := []string{s.Exe, "stream", "-display", s.Display, "-fps", strconv.Itoa(fps), "-max-width", "1600", "-kbps", "2500"}
	if screen.SkipStill {
		argv = append(argv, "-skip-still")
	}
	argv = append(argv, screen.EncoderArgs()...)
	return argv, env, nil
}

// publishArgv is the same capture published by ov-desk itself (v0.77): `publish` in place of `stream`, and the WHIP
// endpoint. The key is not in it (the child's environment carries it).
func publishArgv(streamArgv []string, whip string) []string {
	if len(streamArgv) < 2 || streamArgv[1] != "stream" {
		return nil
	}
	out := append([]string{streamArgv[0], "publish", "-whip", whip}, streamArgv[2:]...)
	return out
}

// screenCommand answers screen_stream: the plugin is asked first (it applies the owner's level and has the capture
// tool), and only once it said yes does the core publish.
func (n *Agent) screenCommand(c protocol.Command, entry *safety.Entry, received mono.Instant, nack func(code, msg string)) {
	var v screenValue
	if err := json.Unmarshal(c.Value, &v); err != nil {
		nack(protocol.FaultBadValue, "value must be {action, …}")
		return
	}
	if msg := unknownFields(protocol.KindScreenStream, c.Value, screenFields...); msg != "" {
		nack(protocol.FaultBadValue, msg)
		return
	}
	if hasField(c.Value, "app") {
		// The computer plugin's answer (plan 129): a live screen of one app is not here yet, and it never streams the
		// whole screen in its place. Said here too, because the start rebuilt for the plugin would not carry app.
		nack(protocol.FaultUnsupported, "screen_stream for one app you have open is not here yet: its picture (screen with app) and its mouse and keyboard (input with app)")
		return
	}
	if v.Action != "stop" && mcp.ScreenStreamDeskTwice(c.Value) {
		// Which desk counts differs by decoder (a null after "private" leaves this struct at private, a map at main):
		// the caller's Link refuses it before asking, and so does this target (a stop still runs).
		nack(protocol.FaultBadValue, "desk is given more than once")
		return
	}
	if v.Desk != "" && !screenDesk.MatchString(v.Desk) {
		nack(protocol.FaultBadValue, "desk is main, private or desk-<name>")
		return
	}
	p := n.mgr.Route(protocol.KindScreenStream, c.Target, "")
	switch v.Action {
	case "take", "give":
		// The person takes over the desk their live screen shows, or gives it back. Only the owner's live screen sends
		// screen_stream through Bot, so no agent can give itself a desk back; another machine's grant (relayed, role
		// machine) never can either. Taking over only takes from the agent, so a latched stop does not refuse it.
		if c.Operator != nil && c.Operator.Role == "machine" {
			nack(protocol.FaultNotAllowed, "only the person's own live screen takes over a desk or gives it back")
			return
		}
		if v.Desk == "" || v.Desk == "main" {
			nack(protocol.FaultBadValue, "take and give name the desk the live screen shows (private or desk-<name>)")
			return
		}
		if p == nil {
			nack(protocol.FaultUnsupported, "no driver on this device has desks (the computer plugin is off)")
			return
		}
		body, _ := json.Marshal(map[string]string{"action": v.Action, "desk": v.Desk})
		wait := p.Begin(n.ctx, c.ID, protocol.KindScreenStream, body, 5000)
		go func() {
			r := wait()
			var msg protocol.Message = protocol.Nack{ID: c.ID, FaultCode: r.FaultCode, Message: r.Message}
			if r.OK {
				msg = protocol.AckData{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds(), Data: r.Data}
			}
			n.dedup.Complete(entry, msg)
			n.send(msg)
		}()
		return
	case "stop":
		if c.Operator != nil && c.Operator.Role == "machine" && p != nil {
			// Another machine's grant: the plugin first says no desk is held from this live screen (and ends its
			// capture in the same step), then the core stops publishing. Its refusal, or no answer, stops nothing: the
			// person's hold ends with that live screen. It ends only the live screen that ran when it came: one the
			// person started while the plugin answered is not its to end.
			// It takes effect only once the plugin agreed: then it ended every capture handed on before it (a start whose
			// answer is still awaited is not published; one published meanwhile ends now). Refused, it changes nothing:
			// a start the person sent before it is still published, and nothing of theirs is ended or released.
			n.screen.startMu.Lock()
			n.screen.seq++
			seq := n.screen.seq
			wait := p.Begin(n.ctx, c.ID, protocol.KindScreenStream, json.RawMessage(`{"action":"stop","by":"machine"}`), 5000)
			n.screen.startMu.Unlock()
			go func() {
				r := wait()
				var msg protocol.Message = protocol.Nack{ID: c.ID, FaultCode: r.FaultCode, Message: r.Message}
				if r.OK {
					n.screen.startMu.Lock()
					n.screen.took(seq, true)
					n.screen.mu.Lock()
					was := n.screen.cur
					n.screen.mu.Unlock()
					stopped := was != nil && was.seq < seq
					if stopped {
						n.endScreen(was, "stopped")
					}
					n.screen.startMu.Unlock()
					data, _ := json.Marshal(map[string]any{"streaming": false, "stopped": stopped})
					msg = protocol.AckData{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds(), Data: data}
				}
				n.dedup.Complete(entry, msg)
				n.send(msg)
			}()
			return
		}
		// A start whose answer has not come yet is superseded: it is not published when it does come.
		n.screen.startMu.Lock()
		n.screen.seq++
		n.screen.took(n.screen.seq, false)
		stopped := n.stopScreen("stopped")
		if p != nil {
			// Best effort: the plugin stops capturing (its answer does not change the core's).
			wait := p.Begin(n.ctx, c.ID+":stop", protocol.KindScreenStream, json.RawMessage(`{"action":"stop"}`), 5000)
			go wait()
		}
		n.screen.startMu.Unlock()
		data, _ := json.Marshal(map[string]any{"streaming": false, "stopped": stopped})
		r := protocol.AckData{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds(), Data: data}
		n.dedup.Complete(entry, r)
		n.send(r)
		return
	case "features":
		// The caller's Link asks this before a start that names a desk (screenDeskSupported): this target streams the
		// desk named. An older one answers "action is start or stop" and drops the desk, so it is never sent one. The
		// yes holds whatever computer plugin runs here: a start is published only once the plugin's answer names the
		// desk asked for (an older plugin drops it and captures the person's own screen), else it is refused.
		r := protocol.AckData{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds(), Data: json.RawMessage(`{"features":["desk"]}`)}
		n.dedup.Complete(entry, r)
		n.send(r)
		return
	case "start":
	default:
		nack(protocol.FaultBadValue, "action is start, stop, take or give")
		return
	}
	st := n.latch.State()
	if st.Local || st.Computer {
		nack(protocol.FaultLocalStop, "stopped on the machine: `openvibe-link resume` on this machine is required")
		return
	}
	if st.Remote {
		nack(protocol.FaultEstopped, st.RemoteReason)
		return
	}
	if err := n.checkScreenURL(v.WHIPURL); err != nil {
		nack(protocol.FaultBadValue, err.Error())
		return
	}
	if v.PublishKey == "" || len(v.PublishKey) > 256 {
		nack(protocol.FaultBadValue, "publish_key is required")
		return
	}
	seconds, fps := ScreenDefaultSeconds, ScreenDefaultFPS
	if v.Seconds != nil {
		seconds = min(max(*v.Seconds, ScreenMinSeconds), ScreenMaxSeconds)
	}
	if v.FPS != nil {
		fps = min(max(*v.FPS, 1), ScreenMaxFPS)
	}
	if p == nil {
		nack(protocol.FaultUnsupported, "no driver on this device captures the screen (the computer plugin is off)")
		return
	}
	// The plugin never sees the URL or the key. It does see the desk: a desk's live screen is that desk's, never the
	// person's own screen.
	start := map[string]any{"action": "start", "seconds": seconds, "fps": fps}
	if v.Desk != "" && v.Desk != "main" {
		start["desk"] = v.Desk
	}
	if c.Operator != nil && c.Operator.Role == "machine" {
		start["by"] = "machine" // it never replaces a live screen the person took a desk over from
	}
	toPlugin, _ := json.Marshal(start)
	byMachine := start["by"] == "machine"
	n.screen.startMu.Lock()
	n.screen.seq++
	seq := n.screen.seq
	if n.screen.pending == nil {
		n.screen.pending = map[uint64]bool{}
	}
	n.screen.pending[seq] = true
	if !byMachine {
		n.screen.took(seq, false) // the person's own start supersedes at once, as their stop does
	}
	wait := p.Begin(n.ctx, c.ID, protocol.KindScreenStream, toPlugin, 15000)
	n.screen.startMu.Unlock()
	key := credentials.NewSecret(v.PublishKey)
	go func() {
		r := wait()
		var msg protocol.Message
		var got struct {
			SID       string        `json:"sid"`
			Native    *screenNative `json:"native"`
			Desk      string        `json:"desk"`
			SIDScoped bool          `json:"sid_scoped"`
		}
		if r.OK {
			_ = json.Unmarshal(r.Data, &got)
		}
		// What is checked here and what is installed below happen before any newer start or stop reaches the plugin.
		n.screen.startMu.Lock()
		delete(n.screen.pending, seq)
		if r.OK && seq > n.screen.lastOK {
			n.screen.lastOK = seq // the plugin replaced every capture begun before this one
		}
		n.settleOrphan()
		desk, named := start["desk"].(string)
		st := n.latch.State()
		// endCapture asks the plugin to end the capture this answer began, which is not published. One that is
		// sid_scoped ends only that capture by its sid. An older one ignores a sid and ends whatever runs, so it is
		// asked only once every newer start handed on was answered and the plugin refused each (settleOrphan): one it
		// said yes to replaced this capture, and its stop would end that one; one it refused left this capture running,
		// and without the stop it would capture unpublished for up to 30 minutes. The stop carries a grant's "by":
		// "machine" when this start or what superseded it was a grant's, so it never ends a live screen the person
		// holds a desk from.
		endCapture := func() {
			if got.SID == "" && got.SIDScoped {
				return
			}
			if !got.SIDScoped {
				n.screen.orphan = &screenOrphan{seq: seq, byMachine: byMachine, id: c.ID + ":stop", p: p}
				n.settleOrphan()
				return
			}
			n.endCaptureNow(p, c.ID+":stop", seq, byMachine, got.SID)
		}
		if r.OK && (n.screen.effective > seq || st.Local || st.Computer || st.Remote) {
			// A newer start or stop took effect before this answer was read, or a stop latched while it was awaited:
			// the plugin has replaced or ended this capture (or refused the newer start and still runs this one, which
			// endCapture ends by its id, never the newer one's). Nothing is published for it; its frames are not this
			// stream's.
			if got.SID != "" {
				endCapture()
			}
			switch {
			case st.Local || st.Computer:
				r = plugins.Reply{FaultCode: protocol.FaultLocalStop, Message: "stopped on the machine while the screen stream started; nothing was published"}
			case st.Remote:
				r = plugins.Reply{FaultCode: protocol.FaultEstopped, Message: st.RemoteReason}
			default:
				r = plugins.Reply{FaultCode: protocol.FaultExpired, Message: "a newer screen_stream start or stop reached the plugin first; nothing was published"}
			}
		} else if r.OK && named && (got.Desk != desk || got.SID == "") {
			// A computer plugin from before plan item 13 (installed on its own) drops the desk and captures the
			// person's own screen: it is published only when the plugin says it captures the desk asked for. The
			// plugin is told to stop the capture it began; nothing reached OpenVibe.Live.
			endCapture()
			r = plugins.Reply{FaultCode: protocol.FaultUnsupported, Message: "the computer plugin on this machine did not say it streams " + desk +
				" (an older plugin streams the person's own screen instead); nothing was published: update the computer plugin"}
		}
		if r.OK {
			if byMachine {
				n.screen.took(seq, true) // a grant's start takes effect once the plugin agreed
			}
			var src video.Source
			var native *video.NativePublisher
			if argv, env, err := got.Native.command(ScreenNativeFPS, n.opt.Config.Screen); err == nil {
				src = &video.CommandSource{Argv: argv, Env: env, KeyframeSignal: screenKeyframeSignal(), Log: n.log}
				// v0.77: ov-desk publishes the stream itself (Rust end to end); the pipe + Go publisher is the fallback.
				if pa := publishArgv(argv, v.WHIPURL); pa != nil && os.Getenv("OPENVIBE_SCREEN_PUBLISH") != "0" {
					native = &video.NativePublisher{Argv: pa, Env: env, Key: key, Log: n.log}
				}
				fps = ScreenNativeFPS
			} else if got.Native != nil {
				n.log.Warn("screen stream: the plugin's native capture was refused; its frames are used", "err", err)
			}
			until := n.startScreen(v.WHIPURL, key, seconds, fps, p.Name(), got.SID, desk, seq, got.SIDScoped, src, native)
			data, _ := json.Marshal(map[string]any{"streaming": true, "seconds": seconds, "fps": fps, "until_ms": until.UnixMilli(), "native": src != nil})
			msg = protocol.AckData{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds(), Data: data}
		} else {
			msg = protocol.Nack{ID: c.ID, FaultCode: r.FaultCode, Message: r.Message}
		}
		n.screen.startMu.Unlock()
		n.dedup.Complete(entry, msg)
		n.send(msg)
	}()
}

// checkScreenURL accepts an https WHIP endpoint with no credentials in it (http only to loopback, for tests).
func (n *Agent) checkScreenURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || len(raw) > 2048 {
		return fmt.Errorf("whip_url must be an https URL")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if ip := net.ParseIP(u.Hostname()); n.opt.VideoLoopback && ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("whip_url must be an https URL")
}

// startScreen publishes the screen until the time is up (replacing a stream that runs) → the end: native's H.264 when
// it is given (ov-desk stream), else the plugin's JPEG frames.
func (n *Agent) startScreen(whip string, key credentials.Secret, seconds, fps int, from, sid, desk string, seq uint64, scoped bool, native video.Source, publisher *video.NativePublisher) time.Time {
	n.stopScreen("replaced")
	ctx, cancel := context.WithCancel(n.ctx)
	until := time.Now().Add(time.Duration(seconds) * time.Second)
	var src video.Source = native
	if src == nil {
		src = &video.JPEGSource{FFmpeg: n.opt.Config.Video.FFmpeg, FPS: fps, W: screenFallbackW, H: screenFallbackH, Log: n.log}
	}
	goPub := func() *video.Publisher {
		return video.NewPublisher(video.Options{WHIPURL: whip, PublishKey: key, ICEServers: n.screenICE(), Log: n.log, IncludeLoopback: n.opt.VideoLoopback})
	}
	s := &screenStream{src: src, from: from, sid: sid, desk: desk, seq: seq, scoped: scoped, until: until, cancel: cancel, done: make(chan struct{})}
	if publisher != nil {
		s.pub = publisher
	} else {
		s.pub = goPub()
	}
	n.screen.mu.Lock()
	n.screen.cur = s
	n.screen.mu.Unlock()
	n.log.Info("screen stream started", "seconds", seconds, "fps", fps, "publisher", map[bool]string{true: "ov-desk", false: "go"}[publisher != nil])
	go func() {
		defer close(s.done)
		if publisher != nil {
			if err := publisher.Run(ctx); err == nil || ctx.Err() != nil {
				return
			}
			// ov-desk cannot publish here (no UDP path: the Go publisher relays through TURN; or an older ov-desk).
			p := goPub()
			s.mu.Lock()
			s.pub = p
			s.mu.Unlock()
			p.Run(ctx, src)
			return
		}
		s.mu.Lock()
		p := s.pub.(*video.Publisher)
		s.mu.Unlock()
		p.Run(ctx, src)
	}()
	go func() {
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				st := n.latch.State()
				switch {
				case st.Local || st.Remote || st.Computer:
					n.endScreen(s, "stopped on the machine")
					return
				case now.After(until.Add(3 * time.Second)):
					n.endScreen(s, "time is up")
					return
				}
			}
		}
	}()
	return until
}

func (n *Agent) screenICE() []protocol.ICEServer {
	if n.opt.Creds == nil {
		return nil
	}
	return n.opt.Creds.ICEServers
}

// endScreen ends s if it is still the running stream.
func (n *Agent) endScreen(s *screenStream, why string) {
	n.screen.mu.Lock()
	if n.screen.cur != s {
		n.screen.mu.Unlock()
		return
	}
	n.screen.cur = nil
	n.screen.mu.Unlock()
	s.cancel()
	n.log.Info("screen stream ended", "why", why)
}

// stopScreen ends the running stream, if any → whether one ran.
func (n *Agent) stopScreen(why string) bool {
	n.screen.mu.Lock()
	s := n.screen.cur
	n.screen.mu.Unlock()
	if s == nil {
		return false
	}
	n.endScreen(s, why)
	return true
}

// endCaptureNow tells plugin p to end the unpublished capture its start seq began: by its sid when the plugin is
// sid_scoped, else whatever runs. Called holding startMu, so no newer start or stop reaches the plugin before it.
func (n *Agent) endCaptureNow(p *plugins.Plugin, id string, seq uint64, byMachine bool, sid string) {
	stop := map[string]string{"action": "stop"}
	if sid != "" {
		stop["sid"] = sid
	}
	if byMachine || (n.screen.effective > seq && n.screen.effectiveByMachine) {
		stop["by"] = "machine"
	}
	b, _ := json.Marshal(stop)
	end := p.Begin(n.ctx, id, protocol.KindScreenStream, b, 5000)
	go end()
}

// settleOrphan stops the unpublished capture of a plugin that ignores a stop's sid once that is safe: no start newer
// than it is still awaited and the plugin refused every one (so it still runs it). One the plugin said yes to replaced
// it: nothing is sent, as that stop would end the newer capture. Called holding startMu.
func (n *Agent) settleOrphan() {
	o := n.screen.orphan
	if o == nil {
		return
	}
	if n.screen.lastOK > o.seq {
		n.screen.orphan = nil
		return
	}
	for s := range n.screen.pending {
		if s > o.seq {
			return
		}
	}
	n.screen.orphan = nil
	n.endCaptureNow(o.p, o.id, o.seq, o.byMachine, "")
}

// took marks the screen_stream command seq as having taken effect (byMachine: another machine's grant's). Called
// holding startMu.
func (s *screenState) took(seq uint64, byMachine bool) {
	if seq > s.effective {
		s.effective, s.effectiveByMachine = seq, byMachine
	}
}

// screenEnded ends the stream the plugin says it ended (by its id), never a newer one.
func (n *Agent) screenEnded(plugin, sid string) {
	n.screen.mu.Lock()
	s := n.screen.cur
	n.screen.mu.Unlock()
	if s != nil && s.from == plugin && s.sid != "" && s.sid == sid {
		n.endScreen(s, "the plugin ended it")
	}
}

// screenPluginState ends a live screen fed by a plugin's frames once that plugin's process is not running (down,
// starting again, stopped). Its capture died with the process, which never says it ended, and the new process's frames
// are not that stream's: from a plugin that tags no frame, the first capture it is started on (the person's own
// screen) would feed the stream still published for a private desk before that start's answer is read. ov-desk's own
// stream (native) is run by the core, not the plugin, and keeps to its time.
func (n *Agent) screenPluginState(o plugins.Output) {
	if state, _ := o.Data["state"].(string); state != plugins.StateReady && state != plugins.StateFaulted {
		n.screenPluginGone(o.Plugin)
	}
}

// screenPluginFault is the plugin going down between state reports (plugin_down): the same.
func (n *Agent) screenPluginFault(o plugins.Output) {
	if code, _ := o.Data["fault_code"].(string); code == protocol.FaultPluginDown {
		n.screenPluginGone(o.Plugin)
	}
}

func (n *Agent) screenPluginGone(plugin string) {
	n.screen.mu.Lock()
	s := n.screen.cur
	n.screen.mu.Unlock()
	if s == nil || s.from != plugin {
		return
	}
	if _, frames := s.src.(framePusher); frames {
		n.endScreen(s, "the plugin stopped")
	}
}

// framePusher is a source fed the plugin's frame files (*video.JPEGSource).
type framePusher interface{ Push(path string) }

// screenFrame passes a plugin's screen frame to the running stream: only the capture its start's answer named (sid).
// Frames from any other plugin or capture are dropped. A frame with no sid feeds only a stream whose plugin did not say
// sid_scoped: the computer plugin from before plan item 13 names no capture in its frames (and runs one capture at a
// time), so its desk's live screen still shows after the core alone is updated.
func (n *Agent) screenFrame(o plugins.Output) {
	n.screen.mu.Lock()
	s := n.screen.cur
	n.screen.mu.Unlock()
	if s == nil || s.from != o.Plugin {
		return
	}
	if sid, has := o.Data["sid"]; has {
		if id, _ := sid.(string); id == "" || id != s.sid {
			return
		}
	} else if s.scoped {
		return
	}
	if j, ok := s.src.(framePusher); ok {
		if p, ok := o.Data["path"].(string); ok {
			j.Push(p)
		}
	}
}

func (n *Agent) screenStatus() ScreenStatus {
	n.screen.mu.Lock()
	s := n.screen.cur
	n.screen.mu.Unlock()
	if s == nil {
		return ScreenStatus{State: video.StateOff}
	}
	s.mu.Lock()
	pub := s.pub
	s.mu.Unlock()
	return ScreenStatus{State: pub.State(), Until: s.until.UTC().Format(time.RFC3339), Frames: pub.Frames(), LastError: pub.LastError()}
}
