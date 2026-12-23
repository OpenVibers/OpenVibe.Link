package main

import (
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/egress"
)

// `openvibe-link status` says what this computer's browsing exit really carried, not only that it is online.
func TestBrowsingText(t *testing.T) {
	today := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		in   *egress.ActivityStatus
		want string
	}{
		{"not offered", nil, ""},
		{"online, nothing carried", &egress.ActivityStatus{State: "ready"}, "Browsing: ready for your cloud desks, nothing carried yet\n"},
		{"carried and refused", &egress.ActivityStatus{State: "ready", Carried: 12, LastCarriedAt: "2026-12-23T14:02:09Z",
			Refused: 2, LastRefusedAt: "2026-12-23T14:05:00Z", LastRefused: egress.RefusedPaused},
			"Browsing: ready for your cloud desks, 12 carried, last at 14:02, 2 refused, last at 14:05: paused (on battery or a metered connection)\n"},
		{"relay down", &egress.ActivityStatus{State: "not ready", Problem: "Link connection refused", Carried: 1, LastCarriedAt: "2026-12-23T09:00:00Z"},
			"Browsing: not ready (Link connection refused), 1 carried, last at 09:00\n"},
		{"shared desk host", &egress.ActivityStatus{State: "off", Problem: "a shared desk host never offers its connection"},
			"Browsing: off (a shared desk host never offers its connection)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := browsingText(tc.in, today); got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
	if got := browsingText(&egress.ActivityStatus{State: "ready", Carried: 1, LastCarriedAt: "2026-12-23T14:02:09Z"}, today.In(time.FixedZone("CET", 3600))); !strings.Contains(got, "last at 15:02") {
		t.Fatalf("not in the computer's own time: %q", got)
	}
	// Link has run for days: the last carried and refused times say their day, not a bare time that reads as today.
	old := &egress.ActivityStatus{State: "ready", Carried: 3, LastCarriedAt: "2026-12-21T14:02:09Z", Refused: 1, LastRefusedAt: "2025-06-01T08:00:00Z", LastRefused: egress.RefusedLimit}
	if got, want := browsingText(old, today), "Browsing: ready for your cloud desks, 3 carried, last at Dec 21 14:02, 1 refused, last at Jun 1 2025 08:00: the month's limit is used\n"; got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	// Late in the evening here is already tomorrow in UTC: "today" is the computer's own day.
	evening := time.Date(2026, 12, 23, 23, 30, 0, 0, time.FixedZone("EST", -5*3600))
	if got := browsingText(&egress.ActivityStatus{State: "ready", Carried: 1, LastCarriedAt: "2026-12-24T04:00:00Z"}, evening); !strings.Contains(got, "last at 23:00\n") {
		t.Fatalf("an hour ago this evening: %q", got)
	}
}
