package agent

import (
	"strings"
	"testing"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/mcp"
)

// machine_use_details names a target's switch exactly where dispatchRelay checks one, and that switch's own name.
func TestDetailsNameTheSwitchTheTargetChecks(t *testing.T) {
	for _, scope := range []string{"agent", "send", "screen", "desk", "computer", "worker"} {
		for _, action := range access.Actions(scope) {
			if !validRelayAction(scope, action) {
				t.Fatalf("%s %s: the relay refuses a listed action", scope, action)
			}
			d, err := mcp.Describe(scope, action)
			if err != nil {
				t.Fatalf("%s %s: %v", scope, action, err)
			}
			gate := d.Actions[0].Gate
			id := capabilityForKind[relayCapability(scope, action)]
			if id == "" && strings.Contains(gate, " switch") {
				t.Fatalf("%s %s names a switch the target never checks: %s", scope, action, gate)
			}
			if id != "" && !strings.Contains(gate, "target's "+id+" switch") {
				t.Fatalf("%s %s: the target checks the %s switch, the details say %q", scope, action, id, gate)
			}
		}
	}
}
