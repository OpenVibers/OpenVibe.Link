package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// MachineUseDesk is the local socket's name for a machine_use that starts a screen_stream of a named desk (plan item
// 13). The MCP process sends that call under this name, never as machine_use: a running Link from before it knows no
// such tool and refuses it ("unknown MCP tool"), where it would relay a machine_use without asking the target first,
// and an older target drops the desk and streams its owner's own screen. The running Link that knows the name runs it
// as machine_use, which asks the target before the start (screenDeskSupported).
const MachineUseDesk = "machine_use_desk"

// ErrDeskTwice refuses a screen_stream whose data gives desk more than once. Decoders disagree on which one counts: a
// map keeps the last ({"desk":"private","desk":null} reads as main), the target's struct keeps "private" (a null
// changes nothing), and an older target drops both and streams its owner's own screen. Such a start is never sent.
var ErrDeskTwice = errors.New("screen_stream data gives desk more than once; give it once: nothing was started")

// SocketTool is the name a tool call goes to the running Link under: MachineUseDesk for a machine_use that starts a
// screen_stream naming a desk other than main, else the tool's own name. The arguments are read as the running Link
// reads them (encoding/json: keys in any letter case, the last of duplicate keys). A start whose data gives desk more
// than once is refused (ErrDeskTwice) before a name is chosen: a running Link from before plan item 13 would relay it.
func SocketTool(name string, args json.RawMessage) (string, error) {
	if name != "machine_use" {
		return name, nil
	}
	var use struct {
		Scope  string          `json:"scope"`
		Action string          `json:"action"`
		Data   json.RawMessage `json:"data"`
	}
	if json.Unmarshal(args, &use) != nil || use.Scope != "screen" || use.Action != protocol.KindScreenStream {
		return name, nil
	}
	if ScreenStreamStop(use.Data) {
		return name, nil
	}
	if ScreenStreamDeskTwice(use.Data) {
		return "", ErrDeskTwice
	}
	if !ScreenStreamNamesDesk(use.Data) {
		return name, nil
	}
	return MachineUseDesk, nil
}

// ScreenStreamDeskTwice: the data's top-level object has more than one desk key, matched in any letter case as
// encoding/json matches it (exact duplicates included, which a map collapses into the last).
func ScreenStreamDeskTwice(data json.RawMessage) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	seen := 0
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return false
		}
		key, _ := t.(string)
		if strings.EqualFold(key, "desk") {
			if seen++; seen > 1 {
				return true
			}
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return false
		}
	}
	return false
}

// ScreenStreamStop: the data is a stop as every target reads it. The action is decoded as screenCommand decodes it,
// with encoding/json (the key in any letter case, the last of duplicate keys), so a start is never read as a stop.
func ScreenStreamStop(data json.RawMessage) bool {
	var v struct {
		Action string `json:"action"`
	}
	return json.Unmarshal(data, &v) == nil && v.Action == "stop"
}

// ScreenStreamNamesDesk: the data carries a desk (in any letter case) other than main, the person's own screen. Data
// that gives desk twice counts as naming one (and is refused by every caller: ScreenStreamDeskTwice).
func ScreenStreamNamesDesk(data json.RawMessage) bool {
	if ScreenStreamDeskTwice(data) {
		return true
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil {
		return false
	}
	for key, value := range object {
		if !strings.EqualFold(key, "desk") {
			continue
		}
		var desk string
		if json.Unmarshal(value, &desk) != nil || (desk != "" && desk != "main") {
			return true
		}
	}
	return false
}
