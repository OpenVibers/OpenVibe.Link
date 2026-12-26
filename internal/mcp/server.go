// Package mcp serves Link's local machine and agent tools over MCP stdio.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
)

const Version = "2025-11-25"

type Caller interface {
	Call(name string, arguments json.RawMessage) (json.RawMessage, error)
}

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func schema(properties map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

// The string limits here are checked in UTF-8 bytes (validate, and the Link after it): MaxBytes says so, and maxLength,
// which counts characters, is the same number.
var textField = map[string]any{"type": "string", "minLength": 1, "maxLength": access.TaskTextMax, MaxBytes: access.TaskTextMax}
var idField = map[string]any{"type": "string", "minLength": 1, "maxLength": 128, MaxBytes: 128}
var scopeField = map[string]any{"type": "string", "enum": []string{"agent", "send", "screen", "desk", "computer", "worker"}}

var Tools = []Tool{
	{"agents_list", "List agents available to this person and their online status.", schema(map[string]any{})},
	{"agent_ask", "Ask an agent and wait for its answer for up to 120 seconds.", schema(map[string]any{"agent": idField, "text": textField, "wait_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 120}}, "agent", "text")},
	{"agent_tell", "Send a message to an agent without waiting for an answer.", schema(map[string]any{"agent": idField, "text": textField, "thread": idField}, "agent", "text")},
	{"agent_inbox", "Read tasks addressed to this local agent.", schema(map[string]any{"agent": idField})},
	{"agent_reply", "Reply to a task in the local agent inbox.", schema(map[string]any{"task": idField, "text": textField}, "task", "text")},
	{"machines_list", "List machines and grants available to this machine.", schema(map[string]any{})},
	{"machine_request_access", "Ask another machine's owner for limited access.", schema(map[string]any{"machine": idField, "scopes": map[string]any{"type": "array", "minItems": 1, "items": scopeField}, "for_seconds": map[string]any{"type": "integer", "minimum": 60, "maximum": 2592000}, "reason": map[string]any{"type": "string", "maxLength": 500, MaxBytes: 500}}, "machine", "scopes")},
	{"machine_use", "Use a held grant for one operation on another machine. Call machine_use_details first for that operation's data, its checks and what is kept.", schema(map[string]any{"machine": idField, "scope": scopeField, "action": idField, "data": map[string]any{"type": "object"}}, "machine", "scope", "action")},
	{DetailsTool, "Show one machine_use scope's operations, or one of them: a versioned JSON Schema of the data it takes, what the target checks before and while it runs it, the relay's limits, and what is kept of it and where.", schema(map[string]any{"scope": scopeField, "action": idField}, "scope")},
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func answer(id json.RawMessage, value any, errCode int, errText string) any {
	if errCode != 0 {
		return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": errCode, "message": errText}}
	}
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": value}
}

// Serve reads one JSON-RPC message per line. Stdout is only the protocol.
func Serve(in io.Reader, out io.Writer, caller Caller) error {
	return ServeOptions(in, out, caller, Options{})
}

// ServeOptions is Serve with the local owner's options.
func ServeOptions(in io.Reader, out io.Writer, caller Caller, opt Options) error {
	// The input is read on its own goroutine, so a client's cancellation is
	// seen while a long call (a batch) still runs; the lines are still
	// handled one at a time, in order.
	lines := make(chan []byte, 64)
	done := make(chan struct{})
	defer close(done)
	cancels := &cancellations{ids: map[string]bool{}}
	var readErr error
	go func() {
		defer close(lines)
		scan := bufio.NewScanner(in)
		scan.Buffer(make([]byte, 4096), maxLine)
		for scan.Scan() {
			line := append([]byte(nil), scan.Bytes()...)
			cancels.note(line)
			select {
			case lines <- line:
			case <-done:
				return
			}
		}
		readErr = scan.Err()
	}()
	enc := json.NewEncoder(out)
	for line := range lines {
		var req request
		if json.Unmarshal(line, &req) != nil || req.JSONRPC != "2.0" {
			if err := enc.Encode(answer(json.RawMessage("null"), nil, -32700, "invalid JSON-RPC message")); err != nil {
				return err
			}
			continue
		}
		if len(req.ID) == 0 {
			continue
		} // notifications need no response
		var result any
		var code int
		var msg string
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": Version, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "openvibe-link", "version": "1"}}
		case "ping":
			result = map[string]any{}
		case "tools/list":
			result = map[string]any{"tools": listed(opt)}
		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if json.Unmarshal(req.Params, &p) != nil {
				code, msg = -32602, "invalid tool parameters"
				break
			}
			if opt.Batch && p.Name == BatchTool {
				id := requestKey(req.ID)
				result, code, msg = runBatch(caller, p.Arguments, func() bool { return cancels.has(id) })
				break
			}
			if err := validate(p.Name, p.Arguments); err != nil {
				code, msg = -32602, err.Error()
				break
			}
			if p.Name == DetailsTool {
				// Answered by this binary, from the same lists its relay checks: no socket, no network.
				result = toolResult(describeCall(p.Arguments))
				break
			}
			if caller == nil {
				code, msg = -32603, "local Link unavailable"
				break
			}
			// A call read while an earlier one (a batch) ran may have been
			// cancelled while it waited: it does not start.
			if cancels.has(requestKey(req.ID)) {
				result = toolResult(nil, errors.New("the call was cancelled before it started"))
				break
			}
			result = toolResult(caller.Call(p.Name, p.Arguments))
		default:
			code, msg = -32601, "method not found"
		}
		cancels.forget(requestKey(req.ID))
		if err := enc.Encode(answer(req.ID, result, code, msg)); err != nil {
			return err
		}
	}
	return readErr
}

// cancellations are the request ids a client has cancelled with
// notifications/cancelled.
type cancellations struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (c *cancellations) note(line []byte) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			RequestID json.RawMessage `json:"requestId"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &m) != nil || len(m.ID) != 0 || m.Method != "notifications/cancelled" || len(m.Params.RequestID) == 0 {
		return
	}
	c.mu.Lock()
	c.ids[requestKey(m.Params.RequestID)] = true
	c.mu.Unlock()
}

func (c *cancellations) has(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ids[id]
}

func (c *cancellations) forget(id string) {
	c.mu.Lock()
	delete(c.ids, id)
	c.mu.Unlock()
}

// requestKey is a JSON-RPC id in one spelling, so 7 and 7 with spaces match.
func requestKey(id json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, id) != nil {
		return string(id)
	}
	return b.String()
}

func toolResult(data json.RawMessage, err error) any {
	if err != nil {
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": err.Error()}}, "isError": true}
	}
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(data)}}, "structuredContent": map[string]any{"data": data}}
}

func validate(name string, raw json.RawMessage) error {
	var tool *Tool
	for i := range Tools {
		if Tools[i].Name == name {
			tool = &Tools[i]
			break
		}
	}
	if tool == nil {
		return errors.New("unknown tool")
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil || args == nil {
		return errors.New("arguments must be an object")
	}
	properties := tool.InputSchema["properties"].(map[string]any)
	for _, required := range tool.InputSchema["required"].([]string) {
		if _, ok := args[required]; !ok {
			return fmt.Errorf("missing %s", required)
		}
	}
	for key, value := range args {
		property, ok := properties[key]
		if !ok {
			return fmt.Errorf("unknown argument %s", key)
		}
		definition := property.(map[string]any)
		switch definition["type"] {
		case "string":
			var s string
			if json.Unmarshal(value, &s) != nil {
				return fmt.Errorf("%s must be text", key)
			}
			if min, ok := definition["minLength"].(int); ok && len(strings.TrimSpace(s)) < min {
				return fmt.Errorf("%s is empty", key)
			}
			if max, ok := definition["maxLength"].(int); ok && utf8.RuneCountInString(s) > max {
				return fmt.Errorf("%s is too long", key)
			}
			if max, ok := definition[MaxBytes].(int); ok && len(s) > max {
				return fmt.Errorf("%s is longer than %d bytes", key, max)
			}
			if allowed, ok := definition["enum"].([]string); ok {
				found := false
				for _, v := range allowed {
					found = found || s == v
				}
				if !found {
					return fmt.Errorf("invalid %s", key)
				}
			}
		case "integer":
			var n int64
			if json.Unmarshal(value, &n) != nil {
				return fmt.Errorf("%s must be an integer", key)
			}
			if min, ok := definition["minimum"].(int); ok && n < int64(min) {
				return fmt.Errorf("%s is too small", key)
			}
			if max, ok := definition["maximum"].(int); ok && n > int64(max) {
				return fmt.Errorf("%s is too large", key)
			}
		case "array":
			var a []string
			if json.Unmarshal(value, &a) != nil {
				return fmt.Errorf("%s must be a list", key)
			}
			if len(a) == 0 {
				return fmt.Errorf("%s is empty", key)
			}
			seen := map[string]bool{}
			for _, s := range a {
				if !scoped(s) || seen[s] {
					return fmt.Errorf("invalid %s", key)
				}
				seen[s] = true
			}
		case "object":
			var object map[string]any
			if json.Unmarshal(value, &object) != nil || object == nil {
				return fmt.Errorf("%s must be an object", key)
			}
		}
	}
	return nil
}

func scoped(s string) bool {
	for _, v := range []string{"agent", "send", "screen", "desk", "computer", "worker"} {
		if s == v {
			return true
		}
	}
	return false
}
