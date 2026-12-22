package mcp

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
)

// DetailsTool is answered here, from what this binary checks, without the local Link: tools/list stays short, and an
// agent asks for the data, the checks and what is kept of only the operation it is about to run.
const DetailsTool = "machine_use_details"

// Detail is one machine_use operation: the data it takes, what the target checks before it runs, and what is kept of it
// beyond the relay's own activity line (empty when nothing is).
type Detail struct {
	Action string `json:"action"`
	Data   string `json:"data"`
	Gate   string `json:"gate"`
	Kept   string `json:"kept,omitempty"`
}

// Details is the answer for one grant scope.
type Details struct {
	Scope   string   `json:"scope"`
	Grant   string   `json:"grant"`
	Level   string   `json:"level,omitempty"`
	Kept    string   `json:"kept"`
	Actions []Detail `json:"actions"`
}

const grantGate = "this machine must hold an active grant for scope %s from the target's owner (machine_request_access). " +
	"Network signs it; the target checks the signature, expiry and revocation again before it runs anything."

const relayKept = "Through the relay, the target adds one line to its activity list (in memory, the newest 30, gone on " +
	"restart) naming this machine, the scope and the grant, and this machine adds one when the answer comes back. Neither " +
	"Link stores the data or the answer."

const computerLevel = "data.level (observe, ask, trusted or full; ask when left out) is refused when the target's own level " +
	"is lower. It never lowers the target's level: the target's own level decides what runs and what waits for its owner."

const actingGate = "refused at observe; at ask the target's owner approves each one on that machine; at trusted or full it runs without asking."

// details hold every operation access.Actions allows, keyed by scope and action. A test checks both lists match.
var details = map[string]map[string]Detail{
	"agent": {"task": {"task", `a platform agent task for an agent registered on the target`, "the target's \"Let my agents talk\" must be on.", "the task waits in the target's agent inbox, on disk, for at most 24 hours."}},
	"send":  {"offer": {"offer", `{"envelope": "<sealed Locker envelope>"} (at most 900,000 characters)`, "the target's Link Send must be on.", "the sealed item waits in the target's memory until its owner accepts or declines it."}},
	"screen": {
		"screen":        {"screen", `{"max_width"?: 320 to 3840}`, "runs at observe; the target's screen switch must be on.", ""},
		"screen_stream": {"screen_stream", `{"action": "start", "whip_url", "publish_key", "seconds"?, "fps"?} or {"action": "stop"}`, "the target's screen switch and its live screen (allow_screen_stream) must be on.", "start publishes the screen live to the stream address in data."},
	},
	"desk": {
		"desk":        {"desk", `{"action": "start" | "stop" | "status" | "list", "desk"?, "kind"?: "browser" | "desktop", "width"?, "height"?}`, "status and list run at observe; start and stop are " + actingGate + " The target's desk switch must be on.", ""},
		"desk.stream": {"desk.stream", `{"action": "start" | "stop" | "status" | "curtain", …}`, "the target's desk switch must be on.", "start publishes the desk live on a stream the target opens."},
	},
	"computer": {
		"exec":    {"exec", `{"argv": ["program", "arg", …], "cwd"?, "timeout_s"?, "stdin"?, "desk"?, "detach"?}`, actingGate + " The target's terminal switch must be on. An approved program runs as the target's account, not only in its folders.", ""},
		"fs":      {"fs", `{"op": "list" | "stat" | "read" | "write" | "mkdir", "path", …}`, "list, stat and read run at observe, inside the target's folders below full; write and mkdir are " + actingGate + " The target's files switch must be on.", ""},
		"input":   {"input", `{"action": "move" | "click" | "double_click" | "right_click" | "scroll" | "type" | "key", "x"?, "y"?, "text"?, "keys"?, "desk"?}`, actingGate + " The target's input switch must be on.", ""},
		"browser": {"browser", `{"action": "open" | "click" | "fill" | "press" | "back" | "read" | "screenshot" | "close" | …, "url"?, "selector"?, "text"?, "desk"?}`, "read, screenshot, close and active_origin run at observe; blind_fill takes a single-use Companion grant as its approval; the others are " + actingGate + " The target's browser switch must be on.", ""},
		"probe":   {"probe", `{"target": "http(s)://…" | "tcp://host:port", "timeout_s"?}`, "a read-only check of the target's own network; runs at observe when the target allows probes.", ""},
	},
	"worker": {
		"run":    {"run", `a platform job with a job id`, "the target must be a worker (--worker); it runs the job as an unprivileged user in a sandbox.", ""},
		"status": {"status", `{"id": "job_…"}`, "only for a job this machine started there.", ""},
		"cancel": {"cancel", `{"id": "job_…"}`, "only for a job this machine started there.", ""},
	},
}

// Describe answers machine_use_details: one scope, and one of its operations when action is not empty.
func Describe(scope, action string) (Details, error) {
	byAction, ok := details[scope]
	if !ok {
		return Details{}, errors.New("unknown scope")
	}
	out := Details{Scope: scope, Grant: fmt.Sprintf(grantGate, scope), Kept: relayKept, Actions: []Detail{}}
	if scope == "computer" {
		out.Level = computerLevel
	}
	for _, name := range access.Actions(scope) {
		if action != "" && name != action {
			continue
		}
		out.Actions = append(out.Actions, byAction[name])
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
