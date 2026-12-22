package plugins

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/mono"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

func TestApprovalBindsPayloadProcessAndExpiry(t *testing.T) {
	p := newPlugin(Spec{Name: "computer"}, slog.Default(), make(chan Output, 8))
	p.state, p.queue = StateReady, make(chan line, 16)
	payload := json.RawMessage(`{"argv":["original"],"number":9007199254740993}`)
	wait := p.Begin(context.Background(), "cloud", "exec", payload, 10000)
	a := p.approval("cloud", 10)
	if a == nil || len(a.Nonce) != 64 || a.Nonce == "cloud" {
		t.Fatal("no independent nonce", a)
	}
	queued := <-p.queue
	payload[10] = 'X'
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(queued.b, &sent); err != nil {
		t.Fatal(err)
	}
	if string(sent["value"]) != `{"argv":["original"],"number":9007199254740993}` {
		t.Fatal("payload changed", string(sent["value"]))
	}
	// A restart invalidates even a delayed event whose cloud ID is reused.
	p.failPending(protocol.FaultPluginDown)
	p.queue = make(chan line, 16)
	p.Begin(context.Background(), "cloud", "exec", json.RawMessage(`{"argv":["replacement"]}`), 10000)
	replacement := p.approval("cloud", 10)
	if replacement.Nonce == a.Nonce || replacement.Digest == a.Digest {
		t.Fatal("replacement reused approval binding")
	}
	if p.ApprovalValid(a) || p.Answer(a, true) == nil {
		t.Fatal("stale process approval accepted")
	}
	if r := wait(); r.FaultCode != protocol.FaultPluginDown {
		t.Fatal(r)
	}
	if !p.ApprovalValid(replacement) {
		t.Fatal("old waiter deleted replacement")
	}
	replacement.expires = mono.Now().Add(-time.Millisecond)
	if p.Answer(replacement, true) == nil {
		t.Fatal("expired approval accepted")
	}
	if len(p.queue) != 1 {
		t.Fatal("stale answer reached plugin")
	}
}

func TestApprovalAnswerIsSingleUse(t *testing.T) {
	p := newPlugin(Spec{Name: "computer"}, slog.Default(), make(chan Output, 8))
	p.state, p.queue = StateReady, make(chan line, 8)
	p.Begin(context.Background(), "cloud", "exec", json.RawMessage(`{}`), 10000)
	a := p.approval("cloud", 10)
	if err := p.Answer(a, false); err != nil {
		t.Fatal(err)
	}
	if err := p.Answer(a, true); err == nil {
		t.Fatal("answer replayed")
	}
	if len(p.queue) != 2 {
		t.Fatal("unexpected messages", len(p.queue))
	}
}

// An edit (copilot: the person's own text for a typing step) goes to the plugin as approved false with the edit beside
// it, so a runtime that does not know edits refuses it; it is single-use like any answer.
func TestApprovalEditGoesAsARefusalCarryingTheText(t *testing.T) {
	p := newPlugin(Spec{Name: "computer"}, slog.Default(), make(chan Output, 8))
	p.state, p.queue = StateReady, make(chan line, 8)
	p.Begin(context.Background(), "cloud", "input", json.RawMessage(`{"action":"type","text":"hello"}`), 10000)
	<-p.queue
	a := p.approval("cloud", 10)
	if err := p.AnswerEdited(a, "bye"); err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	if err := json.Unmarshal((<-p.queue).b, &sent); err != nil {
		t.Fatal(err)
	}
	edit, _ := sent["edit"].(map[string]any)
	if sent["op"] != "approval" || sent["id"] != "cloud" || sent["approved"] != false || edit["text"] != "bye" {
		t.Fatalf("edit answer: %v", sent)
	}
	if p.AnswerEdited(a, "again") == nil || p.Answer(a, true) == nil {
		t.Fatal("an edit was answered twice")
	}
	if p.AnswerEdited(nil, "x") == nil || p.Answer(nil, true) == nil {
		t.Fatal("a missing approval was answered")
	}
}

// The takeover is the Node's own message to the plugin, never a command: nothing from the network can send it.
func TestTakeoverIsTheNodesOwnMessage(t *testing.T) {
	p := newPlugin(Spec{Name: "computer"}, slog.Default(), make(chan Output, 8))
	p.state, p.queue = StateReady, make(chan line, 4)
	if err := p.Takeover(true); err != nil {
		t.Fatal(err)
	}
	if err := p.Takeover(false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`{"op":"takeover","taken":true}`, `{"op":"takeover","taken":false}`} {
		if got := strings.TrimSpace(string((<-p.queue).b)); got != want {
			t.Fatalf("sent %s, want %s", got, want)
		}
	}
	for _, k := range protocol.Kinds {
		if k == "takeover" {
			t.Fatal("takeover must not be a command kind")
		}
	}
}
