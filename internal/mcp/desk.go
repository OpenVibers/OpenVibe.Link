package mcp

import (
	"encoding/json"
	"strings"

	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// MachineUseDesk is the local socket's name for a machine_use that starts a screen_stream of a named desk (plan item
// 13). The MCP process sends that call under this name, never as machine_use: a running Link from before it knows no
// such tool and refuses it ("unknown MCP tool"), where it would relay a machine_use without asking the target first,
// and an older target drops the desk and streams its owner's own screen. The running Link that knows the name runs it
// as machine_use, which asks the target before the start (screenDeskSupported).
const MachineUseDesk = "machine_use_desk"

// SocketTool is the name a tool call goes to the running Link under: MachineUseDesk for a machine_use that starts a
// screen_stream naming a desk other than main, else the tool's own name. The arguments are read as the running Link
// reads them (encoding/json: keys in any letter case, the last of duplicate keys).
func SocketTool(name string, args json.RawMessage) string {
	if name != "machine_use" {
		return name
	}
	var use struct {
		Scope  string          `json:"scope"`
		Action string          `json:"action"`
		Data   json.RawMessage `json:"data"`
	}
	if json.Unmarshal(args, &use) != nil || use.Scope != "screen" || use.Action != protocol.KindScreenStream {
		return name
	}
	if ScreenStreamStop(use.Data) || !ScreenStreamNamesDesk(use.Data) {
		return name
	}
	return MachineUseDesk
}

// ScreenStreamStop: the data is a stop as every target reads it. The action is decoded as screenCommand decodes it,
// with encoding/json (the key in any letter case, the last of duplicate keys), so a start is never read as a stop.
func ScreenStreamStop(data json.RawMessage) bool {
	var v struct {
		Action string `json:"action"`
	}
	return json.Unmarshal(data, &v) == nil && v.Action == "stop"
}

// ScreenStreamNamesDesk: the data carries a desk (in any letter case) other than main, the person's own screen.
func ScreenStreamNamesDesk(data json.RawMessage) bool {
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
