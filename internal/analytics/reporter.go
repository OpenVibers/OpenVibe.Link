package analytics

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
)

// Reporter sends the Link desktop app's page views to the ingest endpoint. It is built only when config.analytics
// is enabled and the configured token environment variable is set; otherwise it is nil and nothing is sent.
type Reporter struct {
	client *Client
	log    *slog.Logger
	now    func() time.Time
}

// NewReporter returns nil when analytics is off or its token is missing (one warning names the empty variable).
func NewReporter(cfg config.AnalyticsConfig, getenv func(string) string, log *slog.Logger) (*Reporter, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if log == nil {
		log = slog.Default()
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	cfg = cfg.WithDefaults()
	token := getenv(cfg.TokenEnv)
	if token == "" {
		log.Warn("analytics off: its token environment variable is not set", "env", cfg.TokenEnv)
		return nil, nil
	}
	client, err := NewClient(cfg.Endpoint, token, nil)
	if err != nil {
		return nil, err
	}
	return &Reporter{client: client, log: log, now: time.Now}, nil
}

// PageView sends one Link desktop page event. The token is never logged or returned.
func (r *Reporter) PageView(ctx context.Context, site, route, method string, status int, bytes int64, duration time.Duration, at time.Time) error {
	if r == nil || r.client == nil {
		return nil
	}
	if at.IsZero() {
		at = r.now()
	}
	if method == "" {
		method = http.MethodGet
	}
	e, err := NewEvent(site, route, at)
	if err != nil {
		return err
	}
	if duration < 0 {
		duration = 0
	}
	if bytes < 0 {
		return fmt.Errorf("analytics: invalid byte count")
	}
	e.Method = method
	e.Status = status
	e.DurationMS = duration.Milliseconds()
	e.Bytes = bytes
	if err := e.Validate(); err != nil {
		return err
	}
	return r.client.Send(ctx, e)
}
