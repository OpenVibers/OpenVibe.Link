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

// detailsRev is the revision of the answer's format, of each operation's contract and of its data schema. A change to a
// field's meaning, or to the data an operation takes, gives them all a new one.
const detailsRev = "5"

// DetailsVersion names the format of a machine_use_details answer and of the data schemas in it.
const DetailsVersion = "openvibe-link.machine_use_details@" + detailsRev

// MaxBytes is the schema keyword for a limit the target counts in UTF-8 bytes, where JSON Schema's maxLength counts
// characters: on a string, the bytes of its text; on an object, the bytes of its JSON text.
const MaxBytes = "x-max-bytes"

// Units says once how every limit in an answer is counted.
const Units = "minLength and maxLength count characters (Unicode code points), as JSON Schema does. x-max-bytes, every " +
	"*_bytes field and every limit given in bytes count UTF-8 bytes: of a string's text, or of the JSON text of an " +
	"object, a request or a frame where it says so. A string with x-max-bytes also has maxLength set to the same number, " +
	"which any text within x-max-bytes meets: x-max-bytes is the limit the target applies."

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

// Kept is one thing an operation leaves behind. Expires says when it stops counting (no longer listed, answered from or
// usable), ExpiresSeconds the same as a number when it is a fixed time; Retained says when it is really deleted, which
// can be later. Max is how many of them are kept at most (the newest).
type Kept struct {
	What           string `json:"what"`
	Where          string `json:"where"`
	Expires        string `json:"expires"`
	ExpiresSeconds int    `json:"expires_seconds,omitempty"`
	Retained       string `json:"retained"`
	Max            int    `json:"max,omitempty"`
}

// The phases of a State.
const (
	PhasePending  = "pending"
	PhaseClosed   = "closed"
	PhaseTimedOut = "timed_out"
)

// State is one phase of what an operation leaves waiting on the target: Status is the value the target reports for
// it, when it reports one.
type State struct {
	Phase  string `json:"phase"`
	Status string `json:"status,omitempty"`
	Means  string `json:"means"`
}

// Detail is one machine_use operation: the contract and JSON Schema of the data it takes, the target switch that
// refuses it (empty when none does), what the target checks before and while it runs, its own transport limits, the
// states of what it leaves waiting, and what is kept of it.
type Detail struct {
	Action   string         `json:"action"`
	Contract string         `json:"contract"`
	Follows  string         `json:"follows,omitempty"`
	Data     map[string]any `json:"data"`
	Switch   string         `json:"switch,omitempty"`
	Policy   []string       `json:"policy"`
	Limits   []string       `json:"limits,omitempty"`
	States   []State        `json:"states,omitempty"`
	Kept     []Kept         `json:"kept"`
}

// The ways a machine_use call ends.
const (
	OutcomeAnswered = "answered"
	OutcomeRefused  = "refused"
	OutcomeFailed   = "failed"
	OutcomeClosed   = "closed"
	OutcomeTimedOut = "timed_out"
)

// Outcome is one way a machine_use call ends: what the answer reads, whether the operation ran on the target ("yes",
// "no", "no or partly", "unknown") and what that means.
type Outcome struct {
	Status string `json:"status"`
	Answer string `json:"answer"`
	Ran    string `json:"ran"`
	Means  string `json:"means"`
}

// Transport is what the relay itself allows every operation, in bytes and seconds, and how a call ends.
type Transport struct {
	MaxLineBytes        int       `json:"max_line_bytes"`
	MaxDataBytes        int       `json:"max_data_bytes"`
	MaxBodyBytes        int       `json:"max_body_bytes"`
	MaxAnswerDataBytes  int       `json:"max_answer_data_bytes"`
	MaxAnswerFrameBytes int       `json:"max_answer_frame_bytes"`
	OpenSeconds         int       `json:"open_seconds"`
	AnswerSeconds       int       `json:"answer_seconds"`
	Notes               []string  `json:"notes"`
	Outcomes            []Outcome `json:"outcomes"`
}

// Details is the answer for one grant scope.
type Details struct {
	Version   string    `json:"version"`
	Units     string    `json:"units"`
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

func seconds(d time.Duration) int { return int(d / time.Second) }

func transport() Transport {
	return Transport{
		MaxLineBytes:        maxLine,
		MaxDataBytes:        access.RelayMaxData,
		MaxBodyBytes:        access.RelayMaxBody,
		MaxAnswerDataBytes:  protocol.MaxAckData,
		MaxAnswerFrameBytes: access.RelayMaxFrame,
		OpenSeconds:         seconds(access.RelayOpenWait),
		AnswerSeconds:       seconds(access.RelayAnswerWait),
		Notes: []string{
			fmt.Sprintf("max_line_bytes: the whole tools/call JSON-RPC line, as UTF-8 bytes; a longer line ends this MCP server. It is checked first, so data is in practice less than %d bytes less the rest of the call", maxLine),
			fmt.Sprintf("max_data_bytes: data's JSON text as this machine's Link receives it, %d bytes at most", access.RelayMaxData),
			fmt.Sprintf("max_body_bytes: the request this machine sends the target, as JSON (its id, action, data and, for computer, level), %d bytes at most; through the relay this is the limit that binds", access.RelayMaxBody),
			fmt.Sprintf("max_answer_data_bytes: the target refuses an answer whose data, as JSON, is over %d bytes (computer, screen and desk operations)", protocol.MaxAckData),
			fmt.Sprintf("max_answer_frame_bytes: this machine closes the relay on an answer frame over %d bytes of JSON. The frame carries the target's whole answer message (its id and latency around the data) with <, > and & in the data's strings written as 6-byte \\u escapes, so an answer the target allows can still be over it: the call then ends at once as closed (\"the relay closed: invalid frame\"), not at the timeout", access.RelayMaxFrame),
			fmt.Sprintf("the target must open the relay within %d seconds and answer within %d seconds of the request", seconds(access.RelayOpenWait), seconds(access.RelayAnswerWait)),
			"one relay opens to a machine at a time: a second call to the same machine while one opens is refused",
			"every call sends a new request id: calling again after a closed or timed-out call runs the operation again",
		},
		Outcomes: []Outcome{
			{Status: OutcomeAnswered, Answer: `{"id", "machine", "scope", "result"}`, Ran: "yes",
				Means: "the target ran it and result is its answer; for agent task, send offer and worker run that is where it waits, not its end: see that operation's states"},
			{Status: OutcomeRefused, Answer: "an error from this machine", Ran: "no",
				Means: fmt.Sprintf("nothing reached the target: invalid arguments, no active grant, a request over max_body_bytes, another relay to that machine opening, the target not opening the relay within %d seconds (\"the other machine did not open the relay in time\"), or the relay closing while it opened", seconds(access.RelayOpenWait))},
			{Status: OutcomeFailed, Answer: "the target's error", Ran: "no or partly",
				Means: "the target answered with an error: refused by its grant check, switch, level, owner or stop before it ran, or failed while it ran"},
			{Status: OutcomeClosed, Answer: "the relay closed: <reason>", Ran: "unknown",
				Means: "the relay closed after the request was sent and before an answer: revoked, expired, invalid frame (an answer frame over max_answer_frame_bytes) or closed by OpenVibe.Bot. The call ends at once; the target may have run the operation, or may still be running it"},
			{Status: OutcomeTimedOut, Answer: fmt.Sprintf("machine did not answer within %d seconds", seconds(access.RelayAnswerWait)), Ran: "unknown",
				Means: fmt.Sprintf("no answer within %d seconds: this machine closes the relay. The target is not told to stop, so the operation may still run there; its answer, when it comes, is dropped on the way (a computer, screen or desk answer stays in the target's answer cache, see kept)", seconds(access.RelayAnswerWait))},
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

func described(s map[string]any, about string) map[string]any {
	if about != "" {
		s["description"] = about
	}
	return s
}

// text is a string the target measures in characters.
func text(min, max int, about string) map[string]any {
	return described(map[string]any{"type": "string", "minLength": min, "maxLength": max}, about)
}

// byteText is a string the target measures in UTF-8 bytes.
func byteText(min, max int, about string) map[string]any {
	s := text(min, max, about)
	s[MaxBytes] = max
	return s
}

func nonEmpty(about string) map[string]any {
	return described(map[string]any{"type": "string", "minLength": 1}, about)
}

func pattern(re string, about string) map[string]any {
	return described(map[string]any{"type": "string", "pattern": re}, about)
}

func address(about string) map[string]any {
	return described(map[string]any{"type": "string", "minLength": 1, "format": "uri"}, about)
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
	return described(s, about)
}

func flag(def bool, about string) map[string]any {
	return described(map[string]any{"type": "boolean", "default": def}, about)
}

func list(items map[string]any, min, max int, about string) map[string]any {
	return described(map[string]any{"type": "array", "items": items, "minItems": min, "maxItems": max}, about)
}

// ---- conditions: what one value of a field requires or refuses ----

// is matches data whose field is one of values.
func is(field string, values ...string) map[string]any {
	return map[string]any{"properties": map[string]any{field: map[string]any{"enum": values}}, "required": []string{field}}
}

// has matches data that carries every one of fields.
func has(fields ...string) map[string]any { return map[string]any{"required": fields} }

// without matches data that carries none of fields.
func without(fields ...string) map[string]any {
	each := make([]any, len(fields))
	for i, f := range fields {
		each[i] = map[string]any{"required": []string{f}}
	}
	return map[string]any{"not": map[string]any{"anyOf": each}}
}

func notMain() map[string]any {
	return map[string]any{"required": []string{"desk"}, "properties": map[string]any{"desk": map[string]any{"not": map[string]any{"const": "main"}}}}
}

// all matches data that every one of parts matches.
func all(parts ...map[string]any) map[string]any {
	each := make([]any, len(parts))
	for i, p := range parts {
		each[i] = p
	}
	return map[string]any{"allOf": each}
}

func when(cond, then map[string]any) map[string]any { return map[string]any{"if": cond, "then": then} }

// rules adds an operation's conditions to its schema.
func rules(s map[string]any, conditions ...map[string]any) map[string]any {
	each := make([]any, len(conditions))
	for i, c := range conditions {
		each[i] = c
	}
	s["allOf"] = each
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
		"$id": "openvibe-link:machine_use/" + scope + "." + action + "@" + detailsRev})
}

func contract(name string) string { return name + "@" + detailsRev }

const deskNamePattern = `^(main|private|desk-[a-z0-9][a-z0-9-]{0,23})$`
const jobIDPattern = `^job_[0-9A-HJKMNP-TV-Z]{26}$`

var levelField = oneOfDefault("ask", "observe", "ask", "trusted", "full")
var deskField = map[string]any{"type": "string", "pattern": deskNamePattern, "default": "main",
	"description": "main is the target's own screen; private or desk-<name> is a desk of its own (the target's desks must be on)"}
var screenStreamDeskField = map[string]any{"type": "string", "pattern": deskNamePattern, "default": "main",
	"description": "start: main is the target's own screen; private or desk-<name> is that desk, which must be running (the target's desks must be on)"}
var copilotField = flag(false, "propose the step for the person at the target to accept or edit, instead of running it")

var pointActions = []string{"move", "click", "double_click", "right_click"}

// ---- what is kept ----

const activityRetained = "in memory until pushed out by newer lines (the newest 30 stay), or the target's restart"

var activityTarget = Kept{What: "one activity line naming this machine, the scope and the grant id, written once the target's switch let the operation through",
	Where: OnTargetMemory, Expires: "never by time", Retained: activityRetained, Max: 30}
var activityCaller = Kept{What: "one activity line naming the target and the scope, on a successful answer", Where: OnCallerMemory,
	Expires: "never by time", Retained: "in memory until pushed out by newer lines (the newest 30 stay), or this Link's restart", Max: 30}

// answerCache is what every operation the target runs as a computer command keeps: its whole answer, data included.
var answerCache = Kept{What: "the operation's answer, with its data (a screenshot, a file's content, a program's output), keyed by the request id: the same id within the expiry gets this answer again instead of running twice",
	Where:   OnTargetMemory,
	Expires: "10 minutes after the request arrived, once answered: the same id after that is answered as already handled, its outcome unknown, and is not run again (a pending one never expires)", ExpiresSeconds: 600,
	Retained: "in memory until the next command reaches the target after it expired, or it is past the newest 4096, or the target restarts: with no later command it stays until the restart. " +
		"After that its request id alone stays in memory, among the newest 16384 forgotten ids, until the target restarts; an id pushed out of those runs again",
	Max: 4096}

var actingLog = Kept{What: "a one-line summary of the acting operation (the program and its arguments, a file's path, size and sha256, the input or the page step), and any approval prompt's summary",
	Where: OnTargetLog, Expires: "never by time", Retained: "as long as the target's system log keeps lines"}

func kept(extra ...Kept) []Kept {
	return append([]Kept{activityTarget, activityCaller}, extra...)
}

// ---- the operations ----

const actingPolicy = "refused at observe; at ask the target's owner approves or denies it on that machine (it waits at most " +
	"the time left on the command); at trusted or full it runs without asking"
const stopPolicy = "refused while the target's stop is latched (`openvibe-link stop`, or a stop from its owner)"

var computerWindow = fmt.Sprintf("the target gives it %d seconds to finish, its owner's approval at ask included", protocol.DefaultComputerMS/1000)
var computerAnswer = fmt.Sprintf("the target refuses an answer whose data is over %d bytes of JSON (max_answer_data_bytes), and this machine closes the relay on an answer frame over %d bytes (max_answer_frame_bytes)", protocol.MaxAckData, access.RelayMaxFrame)

// details hold every operation access.Actions allows, keyed by scope and action. A test checks both lists match.
var details = map[string]map[string]Detail{
	"agent": {"task": {
		Action: "task", Contract: contract("agent.task"),
		Data: with(object(map[string]any{
			"id":           nonEmpty("the task's id; a task id already in the target's inbox is taken once"),
			"to":           nonEmpty("an agent registered on the target (agt_…)"),
			"from":         nonEmpty("the sending agent"),
			"on_behalf_of": nonEmpty("the person the sending agent acts for"),
			"thread":       nonEmpty("the conversation the task belongs to"),
			"from_machine": map[string]any{"type": "string"},
			"created_at":   map[string]any{"type": "string", "description": "RFC 3339"},
			"message": object(map[string]any{"parts": list(object(map[string]any{
				"type": oneOf("text"), "text": byteText(0, access.TaskTextMax, "")}, "type", "text"), 1, 20, "")}, "parts"),
		}, "id", "to", "from", "on_behalf_of", "thread", "message"), map[string]any{MaxBytes: access.TaskMaxBytes}),
		Policy: []string{
			"the target's \"Let my agents talk\" (agents_talk) must be on, and the target must be paired through OpenVibe.Network",
			"to must name an agent registered on the target",
			fmt.Sprintf("the target's inbox holds at most %d tasks", access.InboxMax),
			"the task is queued for the agent to read: no agent CLI is started",
		},
		Limits: []string{fmt.Sprintf("data is at most %d bytes of JSON", access.TaskMaxBytes)},
		States: []State{
			{Phase: PhasePending, Status: "pending", Means: "in the target's inbox: its agent lists it (agent_inbox) and may answer it once (agent_reply)"},
			{Phase: PhaseClosed, Status: "completed", Means: "answered: the reply is kept with the task, and a second reply is refused"},
			{Phase: PhaseTimedOut, Means: fmt.Sprintf("%d hours after it arrived, answered or not: no longer listed and no longer answerable (see kept for when it is deleted)", seconds(access.InboxKeep)/3600)},
		},
		Kept: kept(
			Kept{What: "the task (its text, from, on_behalf_of, thread), its status and, once answered, its reply", Where: OnTargetDisk,
				Expires:        fmt.Sprintf("%d hours after it arrived", seconds(access.InboxKeep)/3600),
				ExpiresSeconds: seconds(access.InboxKeep),
				Retained:       "on the target's disk until the inbox is next written after it expired (a task arrives or a reply is saved); reading the inbox drops it from memory only, so with no later write it stays on disk"},
			Kept{What: "a second activity line naming the task id, its sender and the person it acts for", Where: OnTargetMemory,
				Expires: "never by time", Retained: activityRetained, Max: 30},
		),
	}},
	"send": {"offer": {
		Action: "offer", Contract: contract("send.offer"),
		Data: object(map[string]any{
			"envelope": byteText(1, access.SendMaxEnvelope, "a Locker-sealed envelope for the target; it is never opened on the way"),
		}, "envelope"),
		Policy: []string{
			fmt.Sprintf("this machine first offers it to the target on the LAN for %d seconds, where the target checks the same grant; only when that fails does it go through the relay", seconds(access.SendLANWait)),
			"the target's Link Send must be on",
			"the target's waiting list holds at most 100 items",
		},
		Limits: []string{
			fmt.Sprintf("the envelope is at most %d bytes", access.SendMaxEnvelope),
			fmt.Sprintf("through the relay the whole request must fit in %d bytes of JSON: a larger envelope goes only on the LAN", access.RelayMaxBody),
		},
		States: []State{
			{Phase: PhasePending, Means: "waiting, still sealed, in the target's list for its owner to accept or decline"},
			{Phase: PhaseClosed, Means: "its owner declined it, or accepted it and the item was saved: it leaves the list"},
			{Phase: PhaseTimedOut, Means: "it does not time out: it waits until its owner answers, and is lost if the target restarts first"},
		},
		Kept: []Kept{
			{What: activityTarget.What + ", through the relay only (the LAN hand-over adds none)", Where: activityTarget.Where, Expires: activityTarget.Expires, Retained: activityTarget.Retained, Max: activityTarget.Max},
			activityCaller,
			{What: "the sealed item, still sealed", Where: OnTargetMemory, Expires: "never by time",
				Retained: "in memory until its owner declines it or the accepted item is saved, or the target restarts"},
		},
	}},
	"screen": {
		"screen": {
			Action: "screen", Contract: contract("screen.screen"),
			Data: rules(object(map[string]any{
				"max_width": integer(320, 3840, 1280, "the picture's width"),
				"find":      text(1, 200, "a text to find on the screen: its boxes come back instead of a picture"),
				"desk":      deskField,
			}),
				when(has("find"), map[string]any{"properties": map[string]any{"max_width": map[string]any{"minimum": 640, "default": 2560}}}),
			),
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
			Action: "screen_stream", Contract: contract("screen.screen_stream"),
			Data: rules(object(map[string]any{
				"action":      oneOf("start", "stop"),
				"whip_url":    byteText(1, 2048, "start: the https WHIP endpoint the screen is published to"),
				"publish_key": byteText(1, 256, "start: the key for that endpoint"),
				"seconds":     integer(30, 1800, 600, "start: how long it streams; out-of-range values are clamped"),
				"fps":         integer(1, 5, 2, "start: frames a second; out-of-range values are clamped"),
				"desk":        screenStreamDeskField,
			}, "action"),
				when(is("action", "start"), has("whip_url", "publish_key")),
			),
			Switch: "screen",
			Policy: []string{
				"the target's screen switch must be on, for stop too",
				"start: the target's live screen (allow_screen_stream) must be on and a capture tool present; " + stopPolicy,
				"start streams the desk named: main (the default) is the target's own screen, its owner's; private or desk-<name> is that desk only, never the main screen instead, and needs the target's desks (allow_desk) and the desk running: a desk that does not run is refused (not_ready)",
				"start that names a desk other than main: the caller's Link first asks the target whether it streams the desk named and sends the start only on its yes; a target that does not say so (an older Link drops the desk and would stream its owner's own screen) is refused before anything starts",
				"take and give (the person taking a desk over from its live screen) are not machine_use actions: the target refuses them from another machine's grant",
				"start has no level check: it runs at every level, observe included, without asking the target's owner; the target shows a desktop notice that its screen is live when its notices are on",
				"start publishes to whip_url, which must be https: the target does not check whose endpoint it is",
				"one screen stream at a time: a start replaces the one running, the owner's own included, except one the person took a desk over from: then start and stop are refused (not_allowed) until they give it back or end it",
				"stop ends whichever screen stream runs, at every level and while stopped",
				"a desk host for other people refuses it",
			},
			Limits: []string{"the target allows the plugin 15 seconds to begin; the stream ends at its seconds, on stop, and at once when the target's stop latches"},
			States: []State{
				{Phase: PhasePending, Means: "streaming: start answered with streaming true"},
				{Phase: PhaseClosed, Means: "ended by a stop, by a later start that replaced it, or by the target's stop latching"},
				{Phase: PhaseTimedOut, Means: "ended when its seconds ran out"},
			},
			Kept: kept(answerCache,
				Kept{What: "the screen, live, for the stream's seconds", Where: OnStreamURL, Expires: "when the stream ends", Retained: "as that endpoint keeps it"},
				Kept{What: "the stream's frames in a private (0700) folder", Where: OnTargetDisk, Expires: "when the stream ends", Retained: "deleted when the stream ends"}),
		},
	},
	"desk": {
		"desk": {
			Action: "desk", Contract: contract("desk.desk"),
			Data: rules(object(map[string]any{
				"action":  oneOf("start", "stop", "status", "list"),
				"desk":    map[string]any{"type": "string", "pattern": `^(private|desk-[a-z0-9][a-z0-9-]{0,23})$`, "default": "private"},
				"kind":    oneOfDefault("desktop", "desktop", "browser"),
				"width":   integer(640, 3840, 1280, "start"),
				"height":  integer(480, 2160, 800, "start"),
				"profile": pattern(`^[a-z0-9][a-z0-9-]{0,23}$`, "start: a kept browser profile to start desk-<name> from"),
			}, "action"),
				// desk is private when left out, so a start without desk refuses a profile too.
				when(map[string]any{"properties": map[string]any{"action": map[string]any{"const": "start"}, "desk": map[string]any{"const": "private"}}, "required": []string{"action"}},
					without("profile")),
			),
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
			Action: "desk.stream", Contract: contract("desk.desk_stream"), Follows: "live.agent-stream@1",
			Data: object(map[string]any{
				"action": oneOf("start", "stop", "status", "curtain"),
				"title":  byteText(1, 200, "start; \"AI agent\" when left out"),
				"task": object(map[string]any{
					"source": oneOf("codes", "actor", "desk", "node"),
					"ref":    byteText(1, 200, ""),
					"title":  byteText(1, 200, ""),
					"url":    address("http(s)"),
				}),
				"visibility":  oneOfDefault("private", "private", "unlisted", "public"),
				"allow_sites": list(address("a URL"), 0, 50, "start: sites the stream may show; the curtain goes up elsewhere"),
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
				"stop, status and curtain run at every level and while stopped; curtain needs a running stream",
				"a desk host for other people refuses start",
			},
			Limits: []string{fmt.Sprintf("start may take the target up to 120 seconds, the same as this machine's wait of %d seconds", seconds(access.RelayAnswerWait))},
			Kept: kept(answerCache,
				Kept{What: "the stream (title, task, visibility, allowed sites), its video, and a snapshot of it every 5 seconds", Where: OnLive,
					Expires: "when the target ends its publishing, at stop", Retained: "as OpenVibe.Live keeps an agent stream"}),
		},
	},
	"computer": {
		"exec": {
			Action: "exec", Contract: contract("computer.exec"),
			Data: rules(object(map[string]any{
				"argv": with(list(text(0, 4096, ""), 1, 64, "the program and its arguments"),
					map[string]any{"prefixItems": []any{text(1, 4096, "the program: not empty")}}),
				"cwd":       text(1, 4096, "an absolute folder; below full it must be inside the target's folders"),
				"stdin":     byteText(0, 65536, "not with detach"),
				"timeout_s": integer(1, 600, nil, "at most the target's own timeout_s (30 by default), which is also the default"),
				"desk":      deskField,
				"detach":    flag(false, "leave it running on a desk (not main)"),
				"level":     levelField,
			}, "argv"),
				when(map[string]any{"properties": map[string]any{"detach": map[string]any{"const": true}}, "required": []string{"detach"}},
					all(notMain(), without("stdin"))),
			),
			Switch: "terminal",
			Policy: []string{
				"the target's terminal switch must be on, and its computer plugin must allow programs",
				"it acts: " + actingPolicy + "; " + stopPolicy,
				"a program runs as the target's account, not only in its folders",
			},
			Limits: []string{computerWindow, computerAnswer, "its output is cut at the target's max_output_bytes (65536 bytes by default)"},
			Kept:   kept(answerCache, actingLog),
		},
		"fs": {
			Action: "fs", Contract: contract("computer.fs"),
			Data: rules(object(map[string]any{
				"op":          oneOf("list", "stat", "read", "write", "mkdir"),
				"path":        text(1, 4096, "absolute"),
				"offset":      integer(0, 1<<53, 0, "read"),
				"length":      integer(0, 262144, nil, "read: at most the target's max_read_bytes (262144 bytes by default), which is also the default"),
				"mode":        oneOfDefault("create", "create", "overwrite", "append"),
				"content_b64": map[string]any{"type": "string", "contentEncoding": "base64", "description": "write: at most the target's max_read_bytes (262144 bytes by default) once decoded"},
				"level":       levelField,
			}, "op", "path"),
				when(is("op", "write"), has("content_b64")),
			),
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
			Action: "input", Contract: contract("computer.input"),
			Data: rules(object(map[string]any{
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
				// a point action takes target, or x and y (and width with height), never both
				when(is("action", pointActions...), map[string]any{"oneOf": []any{
					all(has("target"), without("x", "y")),
					all(has("x", "y"), without("target"), map[string]any{"dependentRequired": map[string]any{"width": []string{"height"}, "height": []string{"width"}}}),
				}}),
				when(has("target"), map[string]any{"properties": map[string]any{"action": map[string]any{"enum": pointActions}}}),
				when(is("action", "scroll"), map[string]any{"required": []string{"dy"}, "properties": map[string]any{"dy": map[string]any{"not": map[string]any{"const": 0}}}}),
				when(all(is("action", "scroll"), has("x")), map[string]any{"required": []string{"y"}, "dependentRequired": map[string]any{"width": []string{"height"}, "height": []string{"width"}}}),
				when(is("action", "type"), has("text")),
				when(is("action", "key"), has("keys")),
			),
			Switch: "input",
			Policy: []string{
				"the target's input switch must be on, and its computer plugin must allow input",
				"it acts: " + actingPolicy + "; " + stopPolicy,
				"on a desk the person took over from its live screen it is refused (not_ready) until they give it back, one sent before they took it over included",
			},
			Limits: []string{computerWindow, computerAnswer},
			Kept:   kept(answerCache, actingLog),
		},
		"browser": {
			Action: "browser", Contract: contract("computer.browser"),
			Data: rules(object(map[string]any{
				"action": oneOf("open", "page_check", "click", "fill", "press", "back", "read", "screenshot", "close", "active_origin",
					"blind_fill", "profile_export", "profile_import", "profile_sign_out"),
				"url":        text(1, 2048, "open, page_check: http or https; the target's own network is refused below full"),
				"selector":   text(1, 500, "click, fill: a CSS selector"),
				"text":       text(0, 2000, "fill: the text; click: a button's or link's text (1 to 200 characters) instead of a selector"),
				"key":        oneOf("Enter", "Tab", "Escape", "Backspace", "Delete", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "PageUp", "PageDown", "Home", "End", "Space"),
				"origins":    list(text(1, 2048, "an http(s) origin"), 0, 32, "the task's origins: navigation outside them is refused; an empty list allows none"),
				"widths":     list(integer(320, 1920, nil, ""), 1, 3, "page_check; [390, 1280] by default"),
				"themes":     list(oneOf("dark", "light"), 1, 2, "page_check; both by default"),
				"shots":      flag(true, "page_check: include pictures"),
				"max_width":  integer(320, 2560, 1280, "screenshot"),
				"profile":    map[string]any{"type": "object", MaxBytes: 47000, "description": "profile_import: saved sign-ins, as compact JSON"},
				"site":       pattern(`^[a-z0-9.-]{1,253}$`, "profile_sign_out"),
				"request_id": pattern(`^fr_[A-Za-z0-9_-]{16,64}$`, "blind_fill"),
				"envelope":   byteText(1, 16384, "blind_fill: the single-use Companion grant, sealed to the target"),
				"desk":       deskField,
				"copilot":    copilotField,
				"level":      levelField,
			}, "action"),
				when(is("action", "open", "page_check"), has("url")),
				when(all(is("action", "click"), without("selector")), map[string]any{"required": []string{"text"}, "properties": map[string]any{"text": map[string]any{"minLength": 1, "maxLength": 200}}}),
				when(is("action", "fill"), has("selector", "text")),
				when(is("action", "press"), has("key")),
				when(is("action", "blind_fill"), has("request_id", "envelope")),
				when(is("action", "profile_export", "profile_import", "profile_sign_out"), notMain()),
				when(is("action", "profile_import"), has("profile")),
				when(is("action", "profile_sign_out"), has("site")),
				// copilot proposes open, page_check, click, fill, press and back; the other acting actions keep their own approval
				when(is("action", "blind_fill", "profile_export", "profile_import", "profile_sign_out"), map[string]any{"properties": map[string]any{"copilot": map[string]any{"const": false}}}),
			),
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
			Action: "probe", Contract: contract("computer.probe"),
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
			Action: "run", Contract: contract("worker.run"), Follows: "platform.job@1",
			Data: rules(object(map[string]any{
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
				when(is("class", protocol.ClassFunction, protocol.ClassCode), has("artifact")),
			),
			Policy: []string{
				"the target must run a worker (--worker) that advertises the class; function and code jobs name an artifact the target has registered",
				"the target's worker admits it only within its free job slots and when its egress allows the net asked for",
				"it runs as an unprivileged user in a sandbox; a job from another machine never gets the target's plan logins or a kept sandbox",
				"the answer is the job's acceptance, not its result",
			},
			States: []State{
				{Phase: PhasePending, Means: "accepted and running: worker status and cancel reach it"},
				{Phase: PhaseClosed, Means: "ended (its job_exit): from then status and cancel are refused, and its job_exit stays on the target (see kept)"},
				{Phase: PhaseTimedOut, Means: "a job that reaches its ttl_ms or wall_ms (clamped to the target's caps) is ended like any other: closed from then"},
			},
			Kept: kept(
				Kept{What: "the job's acceptance and then its job_exit (exit code, result, detail, usage)", Where: OnTargetMemory,
					Expires: "never by time", Retained: "in memory until pushed out by newer jobs (the newest 1024 stay), or the target's restart", Max: 1024},
				Kept{What: "which machine started the job", Where: OnTargetMemory, Expires: "when the job ends", Retained: "deleted when the job ends"},
				Kept{What: "the job's started and output frames, sent on the target's own connection", Where: OnBot,
					Expires: "never by time", Retained: "as OpenVibe.Bot keeps job frames"},
				Kept{What: "for a Codes job, a line in the target's Codes task list (a title from its prompt, the folder, the agent, the state)",
					Where: OnTargetDisk, Expires: "at the end of the day it ran, or sooner when pushed out by newer tasks (the newest 50 stay)",
					Retained: "on the target's disk until the list is next saved after that"},
				Kept{What: "a line naming the job id and class when it is accepted or refused", Where: OnTargetLog,
					Expires: "never by time", Retained: "as long as the target's system log keeps lines"},
			),
		},
		"status": {
			Action: "status", Contract: contract("worker.status"),
			Data: object(map[string]any{"id": pattern(jobIDPattern, "")}, "id"),
			Policy: []string{
				"only for a job this machine started there, and only while it runs: once it ends the target no longer records which machine started it, and refuses",
			},
			Kept: kept(),
		},
		"cancel": {
			Action: "cancel", Contract: contract("worker.cancel"),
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
	out := Details{Version: DetailsVersion, Units: Units, Scope: scope, Grant: fmt.Sprintf(grantGate, scope), Transport: transport(), Actions: []Detail{}}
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
