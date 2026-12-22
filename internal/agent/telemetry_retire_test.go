package agent

import (
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// dueFrame is the frame the next telemetry tick sends (the interval has passed), and whether one is sent.
func dueFrame(n *Agent) (protocol.Telemetry, bool) {
	n.mu.Lock()
	n.lastTelem = time.Time{}
	n.mu.Unlock()
	return n.telemetryFrame(false)
}

func pluginState(n *Agent, plugin, state string) {
	n.output(plugins.Output{Plugin: plugin, Kind: plugins.OutState, Data: map[string]any{"state": state}})
}

// AW-03: a speed (or any sensor) a plugin's process measured is not sent as the machine's current reading once that
// process is gone, and Bot, which keeps a machine's last frame until a new one comes, is sent frames without it.
func TestAStoppedPluginsTelemetryIsNotSentAsCurrent(t *testing.T) {
	n := &Agent{telemMS: 500}
	n.output(plugins.Output{Plugin: "ai", Kind: plugins.OutTelemetry,
		Data: map[string]any{"sensors": map[string]any{"ai_busy": 0.0, "ai_model": "llama3.1:8b", "ai_tokens_per_s": 8.0}}})
	if f, ok := dueFrame(n); !ok || f.Sensors["ai_tokens_per_s"] != 8.0 {
		t.Fatalf("the running plugin's speed was not sent: %v %+v", ok, f)
	}
	// A faulted plugin is a running process: its frame stays.
	pluginState(n, "ai", plugins.StateFaulted)
	if f, ok := dueFrame(n); !ok || f.Sensors["ai_tokens_per_s"] != 8.0 {
		t.Fatalf("a faulted (running) plugin's frame was dropped: %v %+v", ok, f)
	}

	// The process exits: its frame goes. With nothing else to report, empty frames go out a few times (one Bot drops
	// inside its 2 Hz window must not leave the old speed there), then nothing.
	pluginState(n, "ai", plugins.StateDown)
	for i := 0; i < telemClearFrames; i++ {
		f, ok := dueFrame(n)
		if !ok {
			t.Fatalf("frame %d: no frame replaced the retired one", i)
		}
		if len(f.Sensors) != 0 || f.Battery != nil || f.Voltage != nil || f.RSSI != nil {
			t.Fatalf("frame %d still carries the stopped plugin's sensors: %+v", i, f)
		}
	}
	if f, ok := dueFrame(n); ok {
		t.Fatalf("empty frames kept going: %+v", f)
	}
	// Starting again (no frame from the new process yet) and stopped change nothing: still not shown.
	pluginState(n, "ai", plugins.StateStarting)
	pluginState(n, "ai", plugins.StateStopped)
	if f, ok := dueFrame(n); ok {
		t.Fatalf("a retired frame came back before the new process reported: %+v", f)
	}

	// The new process reports: its own frame is sent, without the old speed.
	pluginState(n, "ai", plugins.StateReady)
	n.output(plugins.Output{Plugin: "ai", Kind: plugins.OutTelemetry, Data: map[string]any{"sensors": map[string]any{"ai_busy": 0.0}}})
	if f, ok := dueFrame(n); !ok || f.Sensors["ai_busy"] != 0.0 || f.Sensors["ai_tokens_per_s"] != nil {
		t.Fatalf("the new process's frame: %v %+v", ok, f)
	}
}

func TestOnlyTheStoppedPluginsSensorsLeaveTheFrame(t *testing.T) {
	n := &Agent{telemMS: 500}
	n.output(plugins.Output{Plugin: "ai", Kind: plugins.OutTelemetry,
		Data: map[string]any{"sensors": map[string]any{"ai_model": "llama3.1:8b", "ai_tokens_per_s": 8.0}}})
	n.output(plugins.Output{Plugin: "computer", Kind: plugins.OutTelemetry,
		Data: map[string]any{"sensors": map[string]any{"computer_level": "observe"}}})
	pluginState(n, "ai", plugins.StateDown)
	f, ok := dueFrame(n)
	if !ok || f.Sensors["computer_level"] != "observe" || f.Sensors["ai_model"] != nil || f.Sensors["ai_tokens_per_s"] != nil {
		t.Fatalf("frame after the ai plugin stopped: %v %+v", ok, f)
	}
	n.mu.Lock()
	clear := n.telemClear
	n.mu.Unlock()
	if clear != 0 {
		t.Fatalf("a frame with sensors replaces Bot's frame; %d empty frames still queued", clear)
	}

	// Local checks still see the last level the computer plugin said while it restarts (no check gets looser).
	pluginState(n, "computer", plugins.StateDown)
	if lv := n.computerLevel(); lv != "observe" {
		t.Fatalf("computerLevel while the plugin restarts = %q, want the last one it said", lv)
	}
	if f, ok := dueFrame(n); !ok || len(f.Sensors) != 0 {
		t.Fatalf("frame with both plugins stopped: %v %+v", ok, f)
	}
}
