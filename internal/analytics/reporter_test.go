package analytics

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
)

func TestReporterIsOffUntilEnabledAndTokenSet(t *testing.T) {
	called := 0
	r, err := NewReporter(config.AnalyticsConfig{}, func(string) string { called++; return "tok" }, slog.Default())
	if err != nil || r != nil || called != 0 {
		t.Fatalf("disabled reporter: %v %v %d", r, err, called)
	}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	envName := ""
	r, err = NewReporter(config.AnalyticsConfig{Enabled: true}, func(name string) string { envName = name; return "" }, log)
	if err != nil || r != nil {
		t.Fatalf("missing token should switch analytics off: %v %v", r, err)
	}
	if envName != config.DefaultAnalyticsTokenEnv || !strings.Contains(buf.String(), config.DefaultAnalyticsTokenEnv) {
		t.Fatalf("env lookup %q warning %q", envName, buf.String())
	}
}

func TestReporterSendsLinkPanelPageView(t *testing.T) {
	type got struct {
		Auth string
		Path string
		Body []byte
	}
	reqs := make(chan got, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reqs <- got{r.Header.Get("Authorization"), r.URL.Path, b}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	r, err := NewReporter(config.AnalyticsConfig{Enabled: true, Endpoint: srv.URL + "/api/v1/analytics/ingest", TokenEnv: "TEST_ANALYTICS_TOKEN"}, func(name string) string {
		if name == "TEST_ANALYTICS_TOKEN" {
			return "secret-token"
		}
		return ""
	}, slog.Default())
	if err != nil || r == nil {
		t.Fatalf("reporter: %v %v", r, err)
	}
	at := time.Date(2026, 12, 21, 10, 0, 0, 123000000, time.UTC)
	if err := r.PageView(context.Background(), "openvibe.link", "/panel", http.MethodGet, http.StatusOK, 4096, 25*time.Millisecond, at); err != nil {
		t.Fatal(err)
	}
	req := <-reqs
	if req.Auth != "Bearer secret-token" || req.Path != "/api/v1/analytics/ingest" {
		t.Fatalf("request %q %q", req.Auth, req.Path)
	}
	var body struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(req.Body, &body); err != nil || len(body.Events) != 1 {
		t.Fatalf("body %s err %v", req.Body, err)
	}
	ev := body.Events[0]
	if ev["site"] != "openvibe.link" || ev["route"] != "/panel" || ev["method"] != "GET" || ev["status"] != float64(200) ||
		ev["kind"] != "page" || ev["client_class"] != "link" || ev["device_class"] != "desktop" || ev["duration_ms"] != float64(25) || ev["bytes"] != float64(4096) || ev["time"] != "2026-12-21T10:00:00.123Z" {
		t.Fatalf("event %v", ev)
	}
	if strings.Contains(string(req.Body), "secret-token") {
		t.Fatal("token leaked into event body")
	}
}
