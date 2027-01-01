package restream

import (
	"context"
	"testing"
)

// OpenRestream raises an output's epoch when its stream ends and lists it as 'stop' at that higher epoch. The output
// held at the lower one is stopped, and it is reported 'stopped' at the listed epoch: the only one OpenRestream applies.
func TestAStopAtAHigherEpochIsReportedStoppedAtThatEpoch(t *testing.T) {
	cancelled := false
	w := &ownWorker{s: New(Options{}), outs: map[string]*held{}, sessions: map[string]*session{}, stale: map[string]int64{},
		problems: map[string]OutputState{}, sent: map[string]mark{}}
	w.outs["out_1"] = &held{epoch: 3, name: "Twitch", session: "ses_1", cancel: func() { cancelled = true }}
	w.sessions["ses_1"] = &session{stop: func() {}, users: 1}
	w.reconcile(context.Background(), []heartOut{{ID: "out_1", Epoch: 4, Desired: "stop"}})
	if !cancelled {
		t.Fatal("the output held at epoch 3 still runs after OpenRestream listed it as stop at epoch 4")
	}
	states := w.states()
	if len(states) != 1 || states[0].State != "stopped" || states[0].Epoch != 4 || states[0].Name != "Twitch" {
		t.Fatalf("want Twitch reported stopped at epoch 4, got %+v", states)
	}
	// An older list (a lower epoch than the one held) is not this output's end: nothing is said for it.
	w.outs["out_2"] = &held{epoch: 5, name: "Kick", session: "ses_2", cancel: func() {}}
	w.sessions["ses_2"] = &session{stop: func() {}, users: 1}
	w.reconcile(context.Background(), []heartOut{{ID: "out_2", Epoch: 4, Desired: "stop"}})
	for _, st := range w.states() {
		if st.OutputID == "out_2" {
			t.Fatalf("a stop at an older epoch was reported: %+v", st)
		}
	}
}
