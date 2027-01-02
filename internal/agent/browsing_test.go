package agent

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
)

// Each Agent's status shows its own browsing exit only (plan 386). Another Agent in the same process offering its
// connection never shows as this one's: a shared desk host still says off, and a machine that never offered it shows
// nothing (TestRoleFeatures went red in CI because an earlier test's exit showed in its machines' status).
func TestBrowsingStatusIsTheAgentsOwn(t *testing.T) {
	asked := make(chan struct{}, 1)
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case asked <- struct{}{}:
		default:
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(network.Close)
	cfg := config.Default()
	cfg.Plugins = nil
	cfg.Video.Source = "off"
	creds := &credentials.Credentials{Principal: "lnk_browsing_own", Network: network.URL, Server: network.URL}
	n, err := New(Options{Config: cfg, Paths: config.HomePaths(t.TempDir()), Creds: creds, Version: "test",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	n.startPanel(ctx)
	// The exit has started and asked Network for its sign-in.
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("the browsing exit never asked Network for its sign-in")
	}
	if b := n.browsingStatus(); b == nil || b.State != "not ready" {
		t.Errorf("the Agent offering its connection shows its own browsing: %+v", b)
	}

	plain := &Agent{opt: Options{Config: config.Default()}}
	if b := plain.browsingStatus(); b != nil {
		t.Errorf("a machine that never offered its connection shows another Agent's browsing: %+v", b)
	}
	shared := config.Default()
	shared.Plugins = []config.PluginConfig{{Name: "computer", Config: map[string]any{"allow_desk": true, "desk_isolation": "sandbox"}}}
	if b := (&Agent{opt: Options{Config: shared}}).browsingStatus(); b == nil || b.State != "off" {
		t.Errorf("a shared desk host shows another Agent's browsing instead of off: %+v", b)
	}
}

// A person's computer says whether its routes are on (config routes, off by default). A shared desk host never offers
// its connection, for routes neither: a person's desks would be sent to it again (12-13).
func TestRoutesFollowTheConfigAndNeverAShare(t *testing.T) {
	for _, tc := range []struct {
		shared, routes bool
	}{{false, false}, {false, true}, {true, true}} {
		network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		cfg := config.Default()
		cfg.Plugins = nil
		if tc.shared {
			cfg.Plugins = []config.PluginConfig{{Name: "computer", Disabled: true, Config: map[string]any{"allow_desk": true, "desk_isolation": "sandbox"}}}
		}
		cfg.Video.Source = "off"
		cfg.Routes = tc.routes
		creds := &credentials.Credentials{Principal: "lnk_routes_only", Network: network.URL, Server: network.URL}
		n, err := New(Options{Config: cfg, Paths: config.HomePaths(t.TempDir()), Creds: creds, Version: "test",
			Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		n.startPanel(ctx)
		var b = n.browsingStatus()
		for deadline := time.Now().Add(10 * time.Second); !tc.shared && (b == nil || b.Routes == nil) && time.Now().Before(deadline); b = n.browsingStatus() {
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
		network.Close()
		if tc.shared {
			if b == nil || b.State != "off" || b.Routes != nil {
				t.Fatalf("a shared desk host with routes on: %+v", b)
			}
			continue
		}
		if b == nil || b.Routes == nil || b.Routes.On != tc.routes || b.Routes.Only {
			t.Fatalf("routes %v: %+v", tc.routes, b)
		}
	}
}
