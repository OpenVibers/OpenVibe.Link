package analytics

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func ptr(s string) *string { return &s }

func TestEventAndSend(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 0, 0, 123456789, time.UTC)
	event, err := NewEvent("openvibe.link", "/app", at)
	if err != nil {
		t.Fatal(err)
	}
	if event.Time != "2026-12-19T03:00:00.123Z" {
		t.Fatalf("time must be UTC milliseconds, got %q", event.Time)
	}
	event.Country = ptr("US")
	event.ReferrerHost = ptr("openvibe.network")
	event.Visitor = ptr(strings.Repeat("a", 64))
	event.Session = ptr("123e4567-e89b-42d3-a456-426614174000")
	event.Account = ptr("usr_01ARZ3NDEKTSV4RRFFQ69G5FAV")
	event.UTM = map[string]string{"source": "openvibe-menu"}
	if err := event.Validate(); err != nil {
		t.Fatalf("new event invalid: %v", err)
	}

	var method, auth, ctype, path string
	var raw []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, auth, ctype, path = r.Method, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.URL.Path
		raw, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	client, err := NewClient(srv.URL+"/api/v1/analytics/ingest", "fixture-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Send(context.Background(), event); err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if method != http.MethodPost || path != "/api/v1/analytics/ingest" || auth != "Bearer fixture-token" || ctype != "application/json" {
		t.Fatalf("unexpected request %s %s %s %s", method, path, auth, ctype)
	}
	var body map[string][]map[string]any
	if err := json.Unmarshal(raw, &body); err != nil || len(body) != 1 || len(body["events"]) != 1 {
		t.Fatalf("unexpected envelope: %s (%v)", raw, err)
	}
	item := body["events"][0]
	if len(item) != 18 {
		t.Fatalf("event must carry exactly 18 fields, got %d: %v", len(item), item)
	}
	if item["id"] != event.ID || item["time"] != event.Time || item["client_class"] != "link" {
		t.Fatalf("unexpected event %v", item)
	}
	if utm, ok := item["utm"].(map[string]any); !ok || utm["source"] != "openvibe-menu" {
		t.Fatalf("unexpected utm %v", item["utm"])
	}

	noUTM := event
	noUTM.UTM = nil
	if err := client.Send(context.Background(), noUTM); err != nil {
		t.Fatalf("send without utm failed: %v", err)
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if utm, ok := body["events"][0]["utm"].(map[string]any); !ok || len(utm) != 0 {
		t.Fatalf("nil utm must marshal as an empty object, got %v", body["events"][0]["utm"])
	}
}

func TestNewEventRejectsInvalidTargets(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ site, route string }{
		{"openvibe", "/app"},
		{"OpenVibe.link", "/app"},
		{"openvibe.link", ""},
		{"openvibe.link", "//evil"},
		{"openvibe.link", "/a b"},
	} {
		if _, err := NewEvent(tc.site, tc.route, at); err == nil {
			t.Errorf("NewEvent(%q, %q) must be refused", tc.site, tc.route)
		}
	}
}

func TestValidation(t *testing.T) {
	event, _ := NewEvent("openvibe.link", "/app", time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC))
	bad := []struct {
		name   string
		change func(*Event)
	}{
		{"uppercase id", func(e *Event) { e.ID = strings.ToUpper(e.ID) }},
		{"time without millis", func(e *Event) { e.Time = "2026-12-19T03:00:00Z" }},
		{"time with micros", func(e *Event) { e.Time = "2026-12-19T03:00:00.123456Z" }},
		{"single-label site", func(e *Event) { e.Site = "openvibe" }},
		{"double-slash route", func(e *Event) { e.Route = "//evil" }},
		{"route with space", func(e *Event) { e.Route = "/a b" }},
		{"empty method", func(e *Event) { e.Method = "" }},
		{"unknown method", func(e *Event) { e.Method = "FETCH" }},
		{"zero status", func(e *Event) { e.Status = 0 }},
		{"negative duration", func(e *Event) { e.DurationMS = -1 }},
		{"negative bytes", func(e *Event) { e.Bytes = -1 }},
		{"unsafe bytes", func(e *Event) { e.Bytes = maxSafeInt + 1 }},
		{"unknown kind", func(e *Event) { e.Kind = "click" }},
		{"unknown client class", func(e *Event) { e.ClientClass = "desktop" }},
		{"unknown device", func(e *Event) { e.DeviceClass = "watch" }},
		{"bad utm key", func(e *Event) { e.UTM = map[string]string{"ref": "x"} }},
		{"bad referrer", func(e *Event) { e.ReferrerHost = ptr("not a host") }},
		{"country XX", func(e *Event) { e.Country = ptr("XX") }},
		{"bad visitor", func(e *Event) { e.Visitor = ptr("abc") }},
		{"bad session", func(e *Event) { e.Session = ptr("not-a-uuid") }},
		{"bad account", func(e *Event) { e.Account = ptr("42") }},
		{"anonymous visitor", func(e *Event) { e.Anonymous = true; e.Visitor = ptr(strings.Repeat("a", 64)) }},
		{"anonymous utm", func(e *Event) { e.Anonymous = true; e.UTM = map[string]string{"source": "x"} }},
	}
	for _, c := range bad {
		ev := event
		c.change(&ev)
		if err := ev.Validate(); err == nil {
			t.Errorf("%s must be invalid", c.name)
		}
	}
	anon := event
	anon.Anonymous = true
	anon.UTM = map[string]string{}
	if err := anon.Validate(); err != nil {
		t.Fatalf("clean anonymous event invalid: %v", err)
	}
}

func TestClientValidationAndResponses(t *testing.T) {
	event, _ := NewEvent("openvibe.link", "/app", time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC))
	for _, endpoint := range []string{
		"http://analytics.test/api/v1/analytics/ingest",
		"https://analytics.test/api/v1/analytics/ingest?token=leak",
		"https://user@analytics.test/api/v1/analytics/ingest",
		"https://analytics.test/",
	} {
		if _, err := NewClient(endpoint, "tok", nil); err == nil {
			t.Errorf("endpoint %q must be refused", endpoint)
		}
	}
	if _, err := NewClient("https://analytics.test/api/v1/analytics/ingest", "bad token", nil); err == nil {
		t.Fatal("whitespace in token must be refused")
	}

	status := http.StatusAccepted
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if status == http.StatusFound {
			w.Header().Set("Location", "https://elsewhere.test/steal")
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	client, err := NewClient(srv.URL+"/api/v1/analytics/ingest", "tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Send(context.Background()); err == nil {
		t.Fatal("empty batch must be refused")
	}
	tooMany := make([]Event, 101)
	for i := range tooMany {
		tooMany[i] = event
	}
	if err := client.Send(context.Background(), tooMany...); err == nil {
		t.Fatal("oversized batch must be refused")
	}
	hundred := make([]Event, 100)
	for i := range hundred {
		hundred[i] = event
	}
	if err := client.Send(context.Background(), hundred...); err != nil {
		t.Fatalf("100-event batch must be accepted: %v", err)
	}
	status = http.StatusOK
	if err := client.Send(context.Background(), event); err == nil || !strings.Contains(err.Error(), "200") {
		t.Fatalf("non-202 must fail, got %v", err)
	}
	status = http.StatusFound
	hits.Store(0)
	if err := client.Send(context.Background(), event); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("redirect must fail, got %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("redirect must not be followed, got %d requests", hits.Load())
	}
}
