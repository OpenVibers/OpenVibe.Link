package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// BatchTool runs a few machine_use steps on one machine in one call, so an
// agent reads one combined answer instead of one per step. It is offered only
// when the owner turns on `mcp_batch` in Link's config.
const BatchTool = "machine_use_batch"

// The bounds of one batch: steps, the time before a new step may start, and the
// size of all the answers together.
const (
	MaxBatchSteps = 8
	MaxBatchBytes = 1 << 20
)

var BatchBudget = 5 * time.Minute

var now = time.Now

// Options are the local owner's choices for the MCP server.
type Options struct {
	// Batch offers machine_use_batch. Off by default.
	Batch bool
}

var batchStep = schema(map[string]any{"scope": scopeField, "action": idField, "data": map[string]any{"type": "object"}}, "scope", "action")

var batchTool = Tool{BatchTool,
	"Run up to 8 machine_use steps on one machine in order (for example look, click, look again) and get one combined answer. " +
		"Each step is checked exactly like machine_use: the grant, the target's switches and level, and approval at ask. " +
		"The batch stops at the first step that fails, and the steps after it do not run. " +
		"Call machine_use_details first for a step's data.",
	schema(map[string]any{"machine": idField, "steps": map[string]any{"type": "array", "minItems": 1, "maxItems": MaxBatchSteps, "items": batchStep}}, "machine", "steps")}

// listed is the tools/list answer for these options.
func listed(opt Options) []Tool {
	if !opt.Batch {
		return Tools
	}
	return append(append([]Tool{}, Tools...), batchTool)
}

type stepResult struct {
	Step    int             `json:"step"`
	Scope   string          `json:"scope"`
	Action  string          `json:"action"`
	OK      bool            `json:"ok"`
	Skipped bool            `json:"skipped,omitempty"`
	Error   string          `json:"error,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type batchAnswer struct {
	Machine string       `json:"machine"`
	Ran     int          `json:"ran"`
	Of      int          `json:"of"`
	Stopped string       `json:"stopped,omitempty"`
	Steps   []stepResult `json:"steps"`
}

type batchStepArgs struct {
	Scope  string `json:"scope"`
	Action string `json:"action"`
}

// parseBatch checks the whole batch, and every step as the machine_use call it
// becomes, before any step runs.
func parseBatch(raw json.RawMessage) (string, []batchStepArgs, [][]byte, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return "", nil, nil, errors.New("arguments must be an object")
	}
	for key := range fields {
		if key != "machine" && key != "steps" {
			return "", nil, nil, fmt.Errorf("unknown argument %s", key)
		}
	}
	var machine string
	if _, ok := fields["machine"]; !ok {
		return "", nil, nil, errors.New("missing machine")
	}
	_ = json.Unmarshal(fields["machine"], &machine) // each step's machine_use check refuses a machine that is not text
	var items []json.RawMessage
	if _, ok := fields["steps"]; !ok || json.Unmarshal(fields["steps"], &items) != nil || len(items) == 0 {
		return "", nil, nil, errors.New("steps must be a list of at least one step")
	}
	if len(items) > MaxBatchSteps {
		return "", nil, nil, fmt.Errorf("at most %d steps in one batch", MaxBatchSteps)
	}
	steps := make([]batchStepArgs, len(items))
	calls := make([][]byte, len(items))
	for i, item := range items {
		var stepFields map[string]json.RawMessage
		if json.Unmarshal(item, &stepFields) != nil || stepFields == nil || json.Unmarshal(item, &steps[i]) != nil {
			return "", nil, nil, fmt.Errorf("step %d must be an object with a scope and an action", i+1)
		}
		use := map[string]json.RawMessage{"machine": fields["machine"]}
		for key, value := range stepFields {
			if key != "scope" && key != "action" && key != "data" {
				return "", nil, nil, fmt.Errorf("step %d: unknown argument %s", i+1, key)
			}
			use[key] = value
		}
		call, _ := json.Marshal(use)
		if err := validate("machine_use", call); err != nil {
			return "", nil, nil, fmt.Errorf("step %d: %w", i+1, err)
		}
		calls[i] = call
	}
	return machine, steps, calls, nil
}

// runBatch runs the steps in order through the same machine_use call a single
// step uses, and stops at the first refusal, when the time is up or when the
// answers grow too big, or once the client cancels the request (a step that
// already started finishes, but no new one starts). It returns the tools/call
// result or a JSON-RPC error.
func runBatch(caller Caller, raw json.RawMessage, cancelled func() bool) (any, int, string) {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	machine, steps, calls, err := parseBatch(raw)
	if err != nil {
		return nil, -32602, err.Error()
	}
	if caller == nil {
		return nil, -32603, "local Link unavailable"
	}
	answer := batchAnswer{Machine: machine, Of: len(calls), Steps: make([]stepResult, len(calls))}
	start, size := now(), 0
	for i, call := range calls {
		res := &answer.Steps[i]
		res.Step, res.Scope, res.Action = i+1, steps[i].Scope, steps[i].Action
		if answer.Stopped != "" {
			res.Skipped = true
			continue
		}
		if cancelled != nil && cancelled() {
			answer.Stopped = "the batch was cancelled"
			res.Skipped = true
			continue
		}
		if i > 0 && now().Sub(start) > BatchBudget {
			answer.Stopped = "the batch ran out of time"
			res.Skipped = true
			continue
		}
		answer.Ran++
		data, err := caller.Call("machine_use", call)
		switch {
		case err != nil:
			res.Error = err.Error()
			answer.Stopped = fmt.Sprintf("step %d failed", i+1)
		case size+len(data) > MaxBatchBytes:
			res.Error = "this answer is too big for one batch: ask for fewer or smaller pictures"
			answer.Stopped = fmt.Sprintf("step %d answered too much", i+1)
		default:
			size += len(data)
			res.OK, res.Data = true, data
		}
	}
	text, _ := json.Marshal(answer)
	result := map[string]any{"content": []any{map[string]any{"type": "text", "text": string(text)}}, "structuredContent": map[string]any{"data": json.RawMessage(text)}}
	if answer.Stopped != "" {
		result["isError"] = true
	}
	return result, 0, ""
}
