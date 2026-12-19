package agent

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/stream"
	"github.com/OpenVibers/OpenVibe.Link/internal/video"
)

type watchFakeLive struct{}

func (watchFakeLive) State(context.Context, string, credentials.Secret) (stream.State, error) {
	return stream.State{Encode: true}, nil
}
func (watchFakeLive) Renew(context.Context, string, credentials.Secret) (stream.Publish, error) {
	return stream.Publish{}, nil
}
func (watchFakeLive) Curtain(context.Context, string, credentials.Secret, bool, string) error {
	return nil
}
func (watchFakeLive) PostFrame(context.Context, string, credentials.Secret, []byte) error { return nil }
func (watchFakeLive) End(context.Context, string, credentials.Secret) error               { return nil }
func (watchFakeLive) Revoke(context.Context, string, credentials.Secret) error            { return nil }

func newWatchAgent(t *testing.T) (*Agent, *stream.Agent) {
	t.Helper()
	a, err := stream.NewAgent(stream.AgentOptions{Client: watchFakeLive{}, ID: "ags_01J8Z4M2Q0R7T9YV3K6N8P1W2X",
		Publish: stream.Publish{WHIPURL: "https://whip.example/whip/agent/ags_01J8Z4M2Q0R7T9YV3K6N8P1W2X",
			Ticket: credentials.NewSecret("wpt_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"), ExpiresAt: time.Now().Add(time.Hour)},
		Plugin: "computer", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		CurtainFrames: []video.Sample{{Data: []byte("C"), Key: true}}})
	if err != nil {
		t.Fatal(err)
	}
	n := &Agent{}
	n.deskStream = a
	return n, a
}

func TestAPluginStateThatIsNotReadyRaisesTheCurtain(t *testing.T) {
	n, a := newWatchAgent(t)
	if a.Status().Curtain {
		t.Fatal("the stream started with the curtain up")
	}
	n.deskPluginState(plugins.Output{Plugin: "computer", Data: map[string]any{"state": plugins.StateDown}})
	if !a.Status().Curtain {
		t.Fatal("the plugin going down did not raise the curtain")
	}
	// Another plugin's state is not this stream's business.
	n.deskPluginState(plugins.Output{Plugin: "dryrun", Data: map[string]any{"state": plugins.StateReady}})
	if !a.Status().Curtain {
		t.Fatal("another plugin's state lowered it")
	}
	n.deskPluginFault(plugins.Output{Plugin: "computer", Data: map[string]any{"fault_code": protocol.FaultPluginDown}})
	if !a.Status().Curtain {
		t.Fatal("plugin_down did not keep it up")
	}
}

func TestACurtainHeartbeatFromThePluginIsObserved(t *testing.T) {
	n, a := newWatchAgent(t)
	n.deskCurtainEvent("dryrun", map[string]any{"up": true, "reason": "password_field"})
	if a.Status().Curtain {
		t.Fatal("another plugin's curtain moved this stream")
	}
	n.deskCurtainEvent("computer", map[string]any{"up": true, "reason": "password_field", "heartbeat": true})
	if !a.Status().Curtain {
		t.Fatal("a heartbeat saying up did not raise the curtain")
	}
	n.deskCurtainEvent("computer", map[string]any{"up": false, "reason": "detector", "heartbeat": true})
	if !a.Status().Curtain {
		t.Fatal("one clear heartbeat lowered the curtain without the hold")
	}
}

func TestDeskCaptureEndsOnlyItsBoundPublisher(t *testing.T) {
	n, a := newWatchAgent(t)
	n.deskCapture = deskCaptureID{"computer", "current"}
	for _, event := range []struct{ plugin, sid string }{
		{"computer", ""}, {"other", "current"}, {"computer", "previous"},
	} {
		n.output(plugins.Output{Plugin: event.plugin, Kind: plugins.OutEvent,
			Data: map[string]any{"name": "desk_stream_ended", "sid": event.sid}})
		if n.currentDeskStream() != a {
			t.Fatalf("foreign or delayed event ended the current publisher: %+v", event)
		}
	}
	n.deskCurtainEvent("computer", map[string]any{"sid": "previous", "up": true})
	if a.Status().Curtain {
		t.Fatal("stale cast moved the replacement's curtain")
	}
	n.output(plugins.Output{Plugin: "computer", Kind: plugins.OutEvent,
		Data: map[string]any{"name": "desk_stream_ended", "sid": "current"}})
	if n.currentDeskStream() != nil || n.deskStreamStatus() != nil {
		t.Fatal("matching capture end left status running")
	}
}

func TestDeskCaptureEndBeforeAckCannotInstallPublisher(t *testing.T) {
	n, a := newWatchAgent(t)
	n.deskCapture = deskCaptureID{"computer", "old"}
	key := deskCaptureID{"computer", "pending"}
	start := n.beginDeskStream(key)
	n.deskStreamEnded(key.plugin, key.sid)
	if installed, revoked := n.finishDeskStreamStart(key, start, a, true, nil); installed || revoked {
		t.Fatal("capture end before ACK must close normally without starting a publisher")
	}
	if n.currentDeskStream() != a {
		t.Fatal("ending a pending capture stopped the still-bound older publisher")
	}
	start = n.beginDeskStream(key)
	if !n.stopDeskStream(true) {
		t.Fatal("E-stop did not remove the active publisher")
	}
	if installed, revoked := n.finishDeskStreamStart(key, start, a, true, nil); installed || !revoked {
		t.Fatal("E-stop must revoke the pending publisher too")
	}
}
