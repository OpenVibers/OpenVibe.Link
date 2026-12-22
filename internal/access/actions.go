package access

import "github.com/OpenVibers/OpenVibe.Link/internal/protocol"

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
