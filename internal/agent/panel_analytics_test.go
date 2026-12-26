package agent

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
)

func TestPanelOpenReportsLinkPageViewWhenAnalyticsEnabled(t *testing.T) {
	type event struct {
		Site        string `json:"site"`
		Route       string `json:"route"`
		Kind        string `json:"kind"`
		ClientClass string `json:"client_class"`
		Bytes       int64  `json:"bytes"`
		DurationMS  int64  `json:"duration_ms"`
	}
	reqs := make(chan struct {
		auth  string
		event event
	}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body struct {
			Events []event `json:"events"`
		}
		_ = json.Unmarshal(b, &body)
		if len(body.Events) != 1 {
			t.Errorf("events %d", len(body.Events))
		} else {
			reqs <- struct {
				auth  string
				event event
			}{r.Header.Get("Authorization"), body.Events[0]}
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	t.Setenv("OPENVIBE_ANALYTICS_TOKEN", "panel-token")
	dir := t.TempDir()
	a, err := New(Options{
		Config: &config.Config{Analytics: config.AnalyticsConfig{Enabled: true, Endpoint: srv.URL + "/api/v1/analytics/ingest"}},
		Paths:  config.Paths{ConfigDir: dir, StateDir: dir},
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.analytics == nil {
		t.Fatal("analytics reporter not built for an enabled config")
	}
	a.notePanelView(http.MethodGet, "/panel", http.StatusOK, 4096, 25*time.Millisecond)
	select {
	case got := <-reqs:
		if got.auth != "Bearer panel-token" || got.event.Site != "openvibe.link" || got.event.Route != "/panel" ||
			got.event.Kind != "page" || got.event.ClientClass != "link" || got.event.Bytes != 4096 || got.event.DurationMS != 25 {
			t.Fatalf("event %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no analytics page view sent")
	}
	// Only the page itself counts; HEAD, assets and API requests are not page views.
	a.notePanelView(http.MethodHead, "/panel", http.StatusOK, 4096, time.Millisecond)
	a.notePanelView(http.MethodGet, "/panel/panel.css", http.StatusOK, 100, time.Millisecond)
	select {
	case got := <-reqs:
		t.Fatalf("unexpected extra event %+v", got)
	case <-time.After(150 * time.Millisecond):
	}
}
