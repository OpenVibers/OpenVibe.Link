package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// DetailsTool is answered here, from what this binary checks, without the local Link: tools/list stays short, and an
// agent asks for the data, the checks and what is kept of only the operation it is about to run.
const DetailsTool = "machine_use_details"

// DetailsVersion names the format of a machine_use_details answer and of the data schemas in it. A change to a
// field's meaning, or to the data an operation takes, gives it a new version.
const DetailsVersion = "openvibe-link.machine_use_details@2"

// Where a kept thing lives.
const (
	OnTargetMemory = "target memory"
	OnTargetDisk   = "target disk"
	OnTargetLog    = "target log"
	OnCallerMemory = "this machine's memory"
	OnBot          = "OpenVibe.Bot"
	OnLive         = "OpenVibe.Live"
	OnStreamURL    = "the stream address in data"
)

// Kept is one thing an operation leaves behind: what, where, and until when. Max is how many of them are kept at most
// (the newest), Seconds how long, when there is such a bound.
type Kept struct {
	What    string `json:"what"`
	Where   string `json:"where"`
	Until   string `json:"until"`
	Max     int    `json:"max,omitempty"`
	Seconds int    `json:"seconds,omitempty"`
}

// Detail is one machine_use operation: the contract and JSON Schema of the data it takes, the target switch that
// refuses it (empty when none does), what the target checks before and while it runs, its own transport limits, and
// what is kept of it.
type Detail struct {
	Action   string         `json:"action"`
	Contract string         `json:"contract"`
	Follows  string         `json:"follows,omitempty"`
	Data     map[string]any `json:"data"`
	Switch   string         `json:"switch,omitempty"`
	Policy   []string       `json:"policy"`
	Limits   []string       `json:"limits,omitempty"`
	Kept     []Kept         `json:"kept"`
}

// Transport is what the relay itself allows every operation, in bytes and seconds.
type Transport struct {
	MaxDataBytes   int      `json:"max_data_bytes"`
	MaxBodyBytes   int      `json:"max_body_bytes"`
	MaxAnswerBytes int      `json:"max_answer_bytes"`
	OpenSeconds    int      `json:"open_seconds"`
	AnswerSeconds  int      `json:"answer_seconds"`
	MaxLineBytes   int      `json:"max_line_bytes"`
	Notes          []string `json:"notes"`
}

// Details is the answer for one grant scope.
type Details struct {
	Version   string    `json:"version"`
	Scope     string    `json:"scope"`
	Grant     string    `json:"grant"`
	Level     string    `json:"level,omitempty"`
	Transport Transport `json:"transport"`
	Actions   []Detail  `json:"actions"`
}

// maxLine is the longest JSON-RPC line Serve reads: a machine_use call with its data must fit in it.
const maxLine = 1 << 20

const grantGate = "this machine must hold an active grant for scope %s from the target's owner (machine_request_access). " +
	"Network signs it; this machine and the target each check its signature, audience, sender, scope and expiry before " +
	"anything runs, and the target asks Network that the grant is still active before it runs the request (again for a " +
	"frame more than 5 seconds after its last check): a revoked or expired grant closes the relay."

const computerLevel = "data.level is observe, ask, trusted or full; it is ask when left out, and any other value counts as " +
	"ask. The target refuses the operation when its own level is lower. It never changes the target's level: the " +
	"target's own level decides what runs at once and what waits for its owner's approval."

func transport() Transport {
	return Transport{
		MaxDataBytes:   access.RelayMaxData,
		MaxBodyBytes:   access.RelayMaxBody,
		MaxAnswerBytes: access.RelayMaxFrame,
		OpenSeconds:    int(access.RelayOpenWait / time.Second),
		AnswerSeconds:  int(access.RelayAnswerWait / time.Second),
		MaxLineBytes:   maxLine,
		Notes: []string{
			fmt.Sprintf("the whole machine_use call is one JSON-RPC line of at most %d bytes", maxLine),
			fmt.Sprintf("data is at most %d bytes, and the request sent to the target (its id, action, data and, for computer, level, as JSON) at most %d bytes", access.RelayMaxData, access.RelayMaxBody),
			fmt.Sprintf("the target must open the relay within %d seconds and answer within %d seconds of the request", int(access.RelayOpenWait/time.Second), int(access.RelayAnswerWait/time.Second)),
			fmt.Sprintf("an answer frame larger than %d bytes is dropped by this machine: the call then ends at the %d-second timeout", access.RelayMaxFrame, int(access.RelayAnswerWait/time.Second)),
			"one relay opens to a machine at a time: a second call to the same machine while one opens is refused",
		},
	}
}

// ---- JSON Schema (2020-12) pieces ----

func object(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func text(min, max int, about string) map[string]any {
	s := map[string]any{"type": "string", "minLength": min, "maxLength": max}
	if about != "" {
		s["description"] = about
	}
	return s
}

func nonEmpty(about string) map[string]any {
	return map[string]any{"type": "string", "minLength": 1, "description": about}
}

func pattern(re string, about string) map[string]any {
	s := map[string]any{"type": "string", "pattern": re}
	if about != "" {
		s["description"] = about
	}
	return s
}

func oneOf(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }

func oneOfDefault(def string, values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "default": def}
}

func integer(min, max int64, def any, about string) map[string]any {
	s := map[string]any{"type": "integer", "minimum": min, "maximum": max}
	if def != nil {
		s["default"] = def
	}
	if about != "" {
		s["description"] = about
	}
	return s
}

func flag(def bool, about string) map[string]any {
	s := map[string]any{"type": "boolean", "default": def}
	if about != "" {
		s["description"] = about
	}
	return s
}

func list(items map[string]any, min, max int, about string) map[string]any {
	s := map[string]any{"type": "array", "items": items, "minItems": min, "maxItems": max}
	if about != "" {
		s["description"] = about
	}
	return s
}

func with(props map[string]any, more map[string]any) map[string]any {
	out := make(map[string]any, len(props)+len(more))
	for k, v := range props {
		out[k] = v
	}
	for k, v := range more {
		out[k] = v
	}
	return out
}

// schemaFor gives a data schema its id and draft, so an agent can tell one version of an operation's data from another.
func schemaFor(scope, action string, s map[string]any) map[string]any {
	return with(s, map[string]any{"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id": "openvibe-link:machine_use/" + scope + "." + action + "@2"})
}

const deskNamePattern = `^(main|private|desk-[a-z0-9][a-z0-9-]{0,23})$`
const jobIDPattern = `^job_[0-9A-HJKMNP-TV-Z]{26}$`

var levelField = oneOfDefault("ask", "observe", "ask", "trusted", "full")
var deskField = map[string]any{"type": "string", "pattern": deskNamePattern, "default": "main",
	"description": "main is the target's own screen; private or desk-<name> is a desk of its own (the target's desks must be on)"}
var copilotField = flag(false, "propose the step for the person at the target to accept or edit, instead of running it")

// ---- what is kept ----

var activityTarget = Kept{What: "one activity line naming this machine, the scope and the grant id", Where: OnTargetMemory,
	Until: "pushed out by newer lines, or the target's restart; written once the target's switch let the operation through", Max: 30}
var activityCaller = Kept{What: "one activity line naming the target and the scope, on a successful answer", Where: OnCallerMemory,
	Until: "pushed out by newer lines, or this Link's restart", Max: 30}

// answerCache is what every operation the target runs as a computer command keeps: its whole answer, data included.
var answerCache = Kept{What: "the operation's answer, with its data (a screenshot, a file's content, a program's output), keyed by the request id so a resent request is answered again and never runs twice",
	Where: OnTargetMemory, Until: "dropped, once answered, when a later command reaches the target 10 minutes or more after it arrived, or past the newest 4096, or on the target's restart",
	Max: 4096, Seconds: 600}

var actingLog = Kept{What: "a one-line summary of the acting operation (the program and its arguments, a file's path, size and sha256, the input or the page step), and any approval prompt's summary",
	Where: OnTargetLog, Until: "as long as the target's system log keeps lines"}

func kept(extra ...Kept) []Kept {
	return append([]Kept{activityTarget, activityCaller}, extra...)
}

// ---- the operations ----

const actingPolicy = "refused at observe; at ask the target's owner approves or denies it on that machine (it waits at most " +
	"the time left on the command); at trusted or full it runs without asking"
const stopPolicy = "refused while the target's stop is latched (`openvibe-link stop`, or a stop from its owner)"

var computerWindow = fmt.Sprintf("the target gives it %d seconds to finish, its owner's approval at ask included", protocol.DefaultComputerMS/1000)
var computerAnswer = fmt.Sprintf("the target refuses an answer larger than %d bytes, and this machine drops an answer frame larger than %d bytes", protocol.MaxAckData, access.RelayMaxFrame)

// details hold every operation access.Actions allows, keyed by scope and action. A test checks both lists match.
var details = map[string]map[string]Detail{
	"agent": {"task": {
		Action: "task", Contract: "agent.task@2",
		Data: object(map[string]any{
			"id":           nonEmpty("the task's id; a task id already in the target's inbox is taken once"),
			"to":           nonEmpty("an agent registered on the target (agt_…)"),
			"from":         nonEmpty("the sending agent"),
			"on_behalf_of": nonEmpty("the person the sending agent acts for"),
			"thread":       nonEmpty("the conversation the task belongs to"),
			"from_machine": map[string]any{"type": "string"},
			"created_at":   map[string]any{"type": "string", "description": "RFC 3339"},
			"message": object(map[string]any{"parts": list(object(map[string]any{
				"type": oneOf("text"), "text": text(0, 8000, "at most 8,000 bytes")}, "type", "text"), 1, 20, "")}, "parts"),
		}, "id", "to", "from", "on_behalf_of", "thread", "message"),
		Policy: []string{
			"the target's \"Let my agents talk\" (agents_talk) must be on, and the target must be paired through OpenVibe.Network",
			"to must name an agent registered on the target",
			fmt.Sprintf("the target's inbox holds at most %d tasks", access.InboxMax),
			"the task is queued for the agent to read: no agent CLI is started",
		},
		Limits: []string{"the task is at most 200 KiB as JSON"},
		Kept: kept(
			Kept{What: "the task (its text, from, on_behalf_of, thread) and, once answered, its reply", Where: OnTargetDisk,
				Until: "dropped the next time the target's inbox is read or written after 24 hours", Seconds: int(access.InboxKeep / time.Second)},
			Kept{What: "a second activity line naming the task id, its sender and the person it acts for", Where: OnTargetMemory,
				Until: "pushed out by newer lines, or the target's restart", Max: 30},
		),
	}},
	"send": {"offer": {
		Action: "offer", Contract: "send.offer@2",
		Data: object(map[string]any{
			"envelope": text(1, access.SendMaxEnvelope, "a Locker-sealed envelope for the target; it is never opened on the way"),
		}, "envelope"),
		Policy: []string{
			fmt.Sprintf("this machine first offers it to the target on the LAN for %d seconds, where the target checks the same grant; only when that fails does it go through the relay", int(access.SendLANWait/time.Second)),
			"the target's Link Send must be on",
			"the target's waiting list holds at most 100 items",
		},
		Limits: []string{
			fmt.Sprintf("the envelope is at most %d characters", access.SendMaxEnvelope),
			fmt.Sprintf("through the relay the whole request must fit in %d bytes: a larger envelope goes only on the LAN", access.RelayMaxBody),
		},
		Kept: []Kept{
			{What: activityTarget.What + ", through the relay only (the LAN hand-over adds none)", Where: activityTarget.Where, Until: activityTarget.Until, Max: activityTarget.Max},
			activityCaller,
			{What: "the sealed item, still sealed", Where: OnTargetMemory, Until: "its owner accepts or declines it, or the target restarts"},
		},
	}},
	"screen": {
		"screen": {
			Action: "screen", Contract: "screen.screen@2",
			Data: object(map[string]any{
				"max_width": integer(320, 3840, 1280, "the picture's width; with find, 640 to 3840 and 2560 by default"),
				"find":      text(1, 200, "a text to find on the screen: its boxes come back instead of a picture"),
				"desk":      deskField,
			}),
			Switch: "screen",
			Policy: []string{
				"the target's screen switch must be on",
				"it reads: it runs at every level, observe included, and while a stop is latched",
				"a desk other than main needs the target's desks (allow_desk); find needs tesseract on the target",
				"a desk host for other people refuses main: only its own desks",
			},
			Limits: []string{computerWindow, computerAnswer},
			Kept:   kept(answerCache),
		},
		"screen_stream": {
			Action: "screen_stream", Contract: "screen.screen_stream@2",
			Data: object(map[string]any{
				"action":      oneOf("start", "stop"),
				"whip_url":    text(1, 2048, "start: the https WHIP endpoint the screen is published to"),
				"publish_key": text(1, 256, "start: the key for that endpoint"),
				"seconds":     integer(30, 1800, 600, "start: how long it streams; out-of-range values are clamped"),
				"fps":         integer(1, 5, 2, "start: frames a second; out-of-range values are clamped"),
				"desk":        deskField,
			}, "action"),
			Switch: "screen",
			Policy: []string{
				"the target's screen switch must be on, for stop too",
				"start: the target's live screen (allow_screen_stream) must be on and a capture tool present; " + stopPolicy,
				"start has no level check: it runs at every level, observe included, without asking the target's owner; the target shows a desktop notice that its screen is live when its notices are on (not for a private desk)",
				"start publishes to whip_url, which must be https: the target does not check whose endpoint it is",
				"one screen stream at a time: a start replaces the one running, the owner's own included",
				"stop ends whichever screen stream runs, at every level and while stopped",
				"a desk host for other people refuses it",
			},
			Limits: []string{"the target allows the plugin 15 seconds to begin; the stream ends at its seconds, on stop, and at once when the target's stop latches"},
			Kept: kept(answerCache,
				Kept{What: "the screen, live, for the stream's seconds", Where: OnStreamURL, Until: "as that endpoint keeps it"},
				Kept{What: "the stream's frames in a private (0700) folder", Where: OnTargetDisk, Until: "the stream ends"}),
		},
	},
	"desk": {
		"desk": {
			Action: "desk", Contract: "desk.desk@2",
			Data: object(map[string]any{
				"action":  oneOf("start", "stop", "status", "list"),
				"desk":    map[string]any{"type": "string", "pattern": `^(private|desk-[a-z0-9][a-z0-9-]{0,23})$`, "default": "private"},
				"kind":    oneOfDefault("desktop", "desktop", "browser"),
				"width":   integer(640, 3840, 1280, "start"),
				"height":  integer(480, 2160, 800, "start"),
				"profile": pattern(`^[a-z0-9][a-z0-9-]{0,23}$`, "start: a kept browser profile to start desk-<name> from"),
				"level":   levelField,
			}, "action"),
			Switch: "desk",
			Policy: []string{
				"the target's desk switch must be on",
				"status and list read: they run at every level",
				"start and stop need the target's desks (allow_desk) and act: " + actingPolicy + "; " + stopPolicy,
			},
			Limits: []string{computerWindow, computerAnswer},
			Kept:   kept(answerCache, actingLog),
		},
		"desk.stream": {
			Action: "desk.stream", Contract: "desk.desk_stream@2", Follows: "live.agent-stream@1",
			Data: object(map[string]any{
				"action": oneOf("start", "stop", "status", "curtain"),
				"title":  text(1, 200, "start; \"AI agent\" when left out"),
				"task": object(map[string]any{
					"source": oneOf("codes", "actor", "desk", "node"),
					"ref":    text(1, 200, ""),
					"title":  text(1, 200, ""),
					"url":    text(0, 2048, "http(s)"),
				}),
				"visibility":  oneOfDefault("private", "private", "unlisted", "public"),
				"allow_sites": list(text(1, 2048, "a URL"), 0, 50, "start: sites the stream may show; the curtain goes up elsewhere"),
				"desk":        deskField,
				"up":          flag(false, "curtain: raise (true) or lower (false)"),
				"reason":      oneOfDefault("manual", "manual", "site", "detector"),
			}, "action"),
			Switch: "desk",
			Policy: []string{
				"the target's desk switch must be on, for every action",
				"start: the target's desk streams (allow_desk_stream) must be on, and for desk main its live screen (allow_screen_stream) too; it must be paired through OpenVibe.Network; " + stopPolicy,
				"start has no level check: it runs at every level, observe included, without asking the target's owner",
				"start opens the stream on OpenVibe.Live under the target's account with the visibility given: private by default, but unlisted or public when data says so",
				"one desk stream at a time: a start replaces the one running",
				"stop, status and curtain run at every level and while stopped",
				"a desk host for other people refuses start",
			},
			Limits: []string{fmt.Sprintf("start may take the target up to 120 seconds, the same as this machine's wait of %d seconds", int(access.RelayAnswerWait/time.Second))},
			Kept: kept(answerCache,
				Kept{What: "the stream (title, task, visibility, allowed sites), its video, and a snapshot of it every 5 seconds", Where: OnLive,
					Until: "as OpenVibe.Live keeps an agent stream; the target ends its publishing at stop"}),
		},
	},
	"computer": {
		"exec": {
			Action: "exec", Contract: "computer.exec@2",
			Data: object(map[string]any{
				"argv":      list(text(0, 4096, ""), 1, 64, "the program and its arguments; the program is not empty"),
				"cwd":       text(1, 4096, "an absolute folder; below full it must be inside the target's folders"),
				"stdin":     text(0, 65536, "at most 65,536 bytes as UTF-8; not with detach"),
				"timeout_s": integer(1, 600, nil, "at most the target's own timeout_s (30 by default), which is also the default"),
				"desk":      deskField,
				"detach":    flag(false, "leave it running on a desk (not main)"),
				"level":     levelField,
			}, "argv"),
			Switch: "terminal",
			Policy: []string{
				"the target's terminal switch must be on, and its computer plugin must allow programs",
				"it acts: " + actingPolicy + "; " + stopPolicy,
				"a program runs as the target's account, not only in its folders",
			},
			Limits: []string{computerWindow, computerAnswer, "its output is cut at the target's max_output_bytes (64 KiB by default)"},
			Kept:   kept(answerCache, actingLog),
		},
		"fs": {
			Action: "fs", Contract: "computer.fs@2",
			Data: object(map[string]any{
				"op":          oneOf("list", "stat", "read", "write", "mkdir"),
				"path":        text(1, 4096, "absolute"),
				"offset":      integer(0, 1<<53, 0, "read"),
				"length":      integer(0, 262144, nil, "read: at most the target's max_read_bytes (256 KiB by default), which is also the default"),
				"mode":        oneOfDefault("create", "create", "overwrite", "append"),
				"content_b64": map[string]any{"type": "string", "contentEncoding": "base64", "description": "write: at most the target's max_read_bytes once decoded"},
				"level":       levelField,
			}, "op", "path"),
			Switch: "files",
			Policy: []string{
				"the target's files switch must be on",
				"list, stat and read run at every level, inside the target's folders below full",
				"write and mkdir act: " + actingPolicy + "; " + stopPolicy,
				"the target's own control files are refused at every level",
			},
			Limits: []string{computerWindow, computerAnswer},
			Kept:   kept(answerCache, actingLog),
		},
		"input": {
			Action: "input", Contract: "computer.input@2",
			Data: object(map[string]any{
				"action":  oneOf("move", "click", "double_click", "right_click", "scroll", "type", "key"),
				"x":       integer(0, 16384, nil, "with y, for a point action or a scroll at a place"),
				"y":       integer(0, 16384, nil, ""),
				"width":   integer(1, 16384, nil, "with height: the size of the picture x and y were read from"),
				"height":  integer(1, 16384, nil, ""),
				"target":  text(1, 200, "a text on the screen to point at, instead of x and y"),
				"dy":      integer(-20, 20, nil, "scroll: clicks, not 0"),
				"text":    text(1, 2000, "type"),
				"keys":    pattern(`^[A-Za-z0-9_+][A-Za-z0-9_+-]{0,63}$`, "key: one key or chord, for example Return or ctrl+s"),
				"receipt": flag(false, "answer with what the input changed on the screen"),
				"desk":    deskField,
				"copilot": copilotField,
				"level":   levelField,
			}, "action"),
			Switch: "input",
			Policy: []string{
				"the target's input switch must be on, and its computer plugin must allow input",
				"it acts: " + actingPolicy + "; " + stopPolicy,
			},
			Limits: []string{computerWindow, computerAnswer},
			Kept:   kept(answerCache, actingLog),
		},
		"browser": {
			Action: "browser", Contract: "computer.browser@2",
			Data: object(map[string]any{
				"action": oneOf("open", "page_check", "click", "fill", "press", "back", "read", "screenshot", "close", "active_origin",
					"blind_fill", "profile_export", "profile_import", "profile_sign_out"),
				"url":        text(1, 2048, "open, page_check: http or https; the target's own network is refused below full"),
				"selector":   text(1, 500, "click, fill: a CSS selector"),
				"text":       text(0, 2000, "fill: the text; click: a button's or link's text (at most 200) instead of a selector"),
				"key":        oneOf("Enter", "Tab", "Escape", "Backspace", "Delete", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "PageUp", "PageDown", "Home", "End", "Space"),
				"origins":    list(text(1, 2048, "an http(s) origin"), 0, 32, "the task's origins: navigation outside them is refused; an empty list allows none"),
				"widths":     list(integer(320, 1920, nil, ""), 1, 3, "page_check; [390, 1280] by default"),
				"themes":     list(oneOf("dark", "light"), 1, 2, "page_check; both by default"),
				"shots":      flag(true, "page_check: include pictures"),
				"max_width":  integer(320, 2560, 1280, "screenshot"),
				"profile":    map[string]any{"type": "object", "description": "profile_import: saved sign-ins, at most 47,000 bytes"},
				"site":       pattern(`^[a-z0-9.-]{1,253}$`, "profile_sign_out"),
				"request_id": pattern(`^fr_[A-Za-z0-9_-]{16,64}$`, "blind_fill"),
				"envelope":   text(1, 16384, "blind_fill: the single-use Companion grant, sealed to the target"),
				"desk":       deskField,
				"copilot":    copilotField,
				"level":      levelField,
			}, "action"),
			Switch: "browser",
			Policy: []string{
				"the target's browser switch must be on",
				"read, screenshot, close and active_origin read: they run at every level",
				"blind_fill takes its single-use Companion grant as the owner's approval at ask; it is refused at observe and while stopped",
				"the others act: " + actingPolicy + "; " + stopPolicy,
			},
			Limits: []string{computerWindow, computerAnswer},
			Kept:   kept(answerCache, actingLog),
		},
		"probe": {
			Action: "probe", Contract: "computer.probe@2",
			Data: object(map[string]any{
				"target":    text(1, 2048, "http(s)://host/path or tcp://host:port, with no credentials"),
				"timeout_s": integer(1, 30, 10, ""),
				"level":     levelField,
			}, "target"),
			Policy: []string{
				"the target must allow probes (allow_probe); no switch refuses it",
				"a read-only check of the target's own network: it runs at every level",
			},
			Limits: []string{computerWindow, computerAnswer},
			Kept:   kept(answerCache),
		},
	},
	"worker": {
		"run": {
			Action: "run", Contract: "worker.run@2", Follows: "platform.job@1",
			Data: object(map[string]any{
				"id":       pattern(jobIDPattern, "job_<ULID>; not one the target already knows"),
				"class":    oneOf(protocol.RuntimeClasses...),
				"artifact": object(map[string]any{"name": pattern(`^[a-z0-9][a-z0-9._-]{0,127}$`, ""), "version": pattern(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`, "")}, "name", "version"),
				"args":     map[string]any{"type": "object"},
				"ttl_ms":   integer(1, 1<<53, nil, "clamped to the target's cap"),
				"limits": object(map[string]any{
					"wall_ms":   integer(1, 1<<53, nil, "clamped to the target's cap"),
					"cpu_ms":    integer(1, 1<<53, nil, "clamped to the target's cap"),
					"mem_bytes": integer(1, 1<<53, nil, "clamped to the target's cap"),
				}, "wall_ms", "cpu_ms", "mem_bytes"),
				"net": oneOfDefault("deny", "deny", "none", "public", "openvibe-only"),
				"inputs": list(object(map[string]any{
					"name":       pattern(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`, ""),
					"media_id":   pattern(`^med_[0-9A-HJKMNP-TV-Z]{26}$`, ""),
					"sha256":     pattern(`^[0-9a-f]{64}$`, ""),
					"size_bytes": integer(0, 1<<53, nil, ""),
				}, "name", "media_id", "sha256"), 0, 32, "names unique"),
				"sandbox": pattern(`^sbx_[a-z0-9]{8,64}$`, "ignored for a job from another machine"),
			}, "id", "class", "args", "ttl_ms", "limits"),
			Policy: []string{
				"the target must run a worker (--worker) that advertises the class; function and code jobs name an artifact the target has registered",
				"the target's worker admits it only within its free job slots and when its egress allows the net asked for",
				"it runs as an unprivileged user in a sandbox; a job from another machine never gets the target's plan logins or a kept sandbox",
				"the answer is the job's acceptance, not its result",
			},
			Kept: kept(
				Kept{What: "the job's acceptance and then its job_exit (exit code, result, detail, usage)", Where: OnTargetMemory,
					Until: "pushed out by newer jobs, or the target's restart", Max: 1024},
				Kept{What: "which machine started the job", Where: OnTargetMemory, Until: "the job ends"},
				Kept{What: "the job's started and output frames, sent on the target's own connection", Where: OnBot,
					Until: "as OpenVibe.Bot keeps job frames"},
				Kept{What: "for a Codes job, a line in the target's Codes task list (a title from its prompt, the folder, the agent, the state)",
					Where: OnTargetDisk, Until: "through the day it ran (at most 50 tasks)"},
				Kept{What: "a line naming the job id and class when it is accepted or refused", Where: OnTargetLog,
					Until: "as long as the target's system log keeps lines"},
			),
		},
		"status": {
			Action: "status", Contract: "worker.status@2",
			Data: object(map[string]any{"id": pattern(jobIDPattern, "")}, "id"),
			Policy: []string{
				"only for a job this machine started there, and only while it runs: once it ends the target no longer records which machine started it, and refuses",
			},
			Kept: kept(),
		},
		"cancel": {
			Action: "cancel", Contract: "worker.cancel@2",
			Data: object(map[string]any{"id": pattern(jobIDPattern, "")}, "id"),
			Policy: []string{
				"only for a job this machine started there, and only while it runs",
			},
			Kept: kept(),
		},
	},
}

// Describe answers machine_use_details: one scope, and one of its operations when action is not empty.
func Describe(scope, action string) (Details, error) {
	byAction, ok := details[scope]
	if !ok {
		return Details{}, errors.New("unknown scope")
	}
	out := Details{Version: DetailsVersion, Scope: scope, Grant: fmt.Sprintf(grantGate, scope), Transport: transport(), Actions: []Detail{}}
	if scope == "computer" {
		out.Level = computerLevel
	}
	for _, name := range access.Actions(scope) {
		if action != "" && name != action {
			continue
		}
		d := byAction[name]
		d.Data = schemaFor(scope, name, d.Data)
		out.Actions = append(out.Actions, d)
	}
	if len(out.Actions) == 0 {
		return Details{}, errors.New("scope " + scope + " has no action " + action)
	}
	return out, nil
}

func describeCall(raw json.RawMessage) (json.RawMessage, error) {
	var args struct {
		Scope  string `json:"scope"`
		Action string `json:"action"`
	}
	if json.Unmarshal(raw, &args) != nil {
		return nil, errors.New("invalid arguments")
	}
	out, err := Describe(args.Scope, args.Action)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}
