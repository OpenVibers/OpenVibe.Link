package access

import (
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// actions are the operations a machine may run under each grant scope. Both ends of the relay check an operation
// against this list (the caller before it opens a relay, the target before it dispatches), and machine_use_details
// describes exactly these: one list, so the description cannot drift from the gate.
var actions = map[string][]string{
	"agent":    {"task"},
	"send":     {"offer"},
	"screen":   {protocol.KindScreen, protocol.KindScreenStream},
	"desk":     {protocol.KindDesk, protocol.KindDeskStream},
	"computer": {protocol.KindExec, protocol.KindFS, protocol.KindInput, protocol.KindBrowser, protocol.KindProbe},
	"worker":   {"run", "status", "cancel"},
}

// The machine relay's limits. The relay checks these values where it runs and machine_use_details reports the same
// ones, so what an agent is told is what the relay enforces.
const (
	// RelayMaxData is the most machine_use's data may be, as the caller's Link receives it.
	RelayMaxData = 1 << 20
	// RelayMaxBody is the most the request the caller sends may be: its id, action, data and (computer) level, as JSON.
	RelayMaxBody = 256 << 10
	// RelayMaxFrame is the most any relay frame a Link takes may be, so the answer too: a larger one is dropped.
	RelayMaxFrame = 500 << 10
	// RelayOpenWait is how long the caller waits for the target to open the relay.
	RelayOpenWait = 15 * time.Second
	// RelayAnswerWait is how long the caller waits for the target's answer once the request is sent.
	RelayAnswerWait = 120 * time.Second
	// SendMaxEnvelope is the most characters a sealed item's envelope may be, on the LAN and through the relay.
	SendMaxEnvelope = 900000
	// SendLANWait is how long the caller tries the target on the LAN before it sends an offer through the relay.
	SendLANWait = 3 * time.Second
)

// Actions lists the operations a grant scope allows, in a fixed order; none for an unknown scope.
func Actions(scope string) []string {
	return append([]string(nil), actions[scope]...)
}

// ValidAction reports whether a grant scope allows an operation.
func ValidAction(scope, action string) bool {
	for _, a := range actions[scope] {
		if a == action {
			return true
		}
	}
	return false
}
