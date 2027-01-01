package restream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The panel's "Allow places inside my network" counts at once: off while a place inside the network is being sent to
// ends that place, and no other attempt is made.
func TestTurningPrivatePlacesOffEndsARunningOne(t *testing.T) {
	ff, clip := testClip(t)
	server := platformAgain(t, ff, "fake-home-key")
	patient := quickBackoff // the receiver may take a while to listen on a busy machine
	patient.RapidGiveUp = 200
	patient.MaxRestarts = 200
	var allowed atomic.Bool
	allowed.Store(true)
	s := New(Options{FFmpeg: ff, AllowPrivateNow: allowed.Load, Threads: 1, Backoff: patient})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- s.Run(ctx, Source{URL: clip, Input: []string{"-re", "-stream_loop", "-1"}}, []Place{{ID: "home", Server: server, Key: "fake-home-key"}})
	}()
	defer func() { cancel(); <-done }()
	until := func(state string, within time.Duration) State {
		t.Helper()
		for end := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
			all := s.States()
			if len(all) == 1 && all[0].State == state {
				return all[0]
			}
			if time.Now().After(end) {
				t.Fatalf("not %s within %s: %+v", state, within, all)
			}
		}
	}
	until("live", 40*time.Second)
	allowed.Store(false)
	if st := until("refused", 10*time.Second); !strings.Contains(st.LastError, "inside a network") {
		t.Fatalf("says why: %+v", st)
	}
}

// OpenRestream may ask for a heartbeat as slow as one a minute; the panel is told every showEvery all the same, or it would take
// a running restream for an ended one.
func TestThePanelIsToldBetweenSlowHeartbeats(t *testing.T) {
	old := showEvery
	showEvery = 30 * time.Millisecond
	defer func() { showEvery = old }()
	var beats atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			beats.Add(1)
			_, _ = w.Write([]byte(`{"outputs":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"machine":{"id":"mch_1"},"heartbeat_ms":60000,"lease_ms":180000}`))
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var told atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- RunOwn(ctx, OwnOptions{Base: srv.URL, Name: "test", Token: func(context.Context) (string, error) { return "t", nil },
			Sender: Options{FFmpeg: "ffmpeg"}, Status: func([]OutputState, *Sender) {
				if told.Add(1) == 4 {
					cancel()
				}
			}})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("told %d times in 20 s", told.Load())
	}
	if beats.Load() != 1 {
		t.Fatalf("%d heartbeats, want 1", beats.Load())
	}
}
