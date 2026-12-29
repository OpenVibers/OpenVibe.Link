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
