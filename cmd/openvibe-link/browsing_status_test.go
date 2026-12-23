package main

import (
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/egress"
)

// `openvibe-link status` says what this computer's browsing exit really carried, not only that it is online.
func TestBrowsingText(t *testing.T) {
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
			if got := browsingText(tc.in, time.UTC); got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
	if got := browsingText(&egress.ActivityStatus{State: "ready", Carried: 1, LastCarriedAt: "2026-12-23T14:02:09Z"}, time.FixedZone("CET", 3600)); !strings.Contains(got, "last at 15:02") {
		t.Fatalf("not in the computer's own time: %q", got)
	}
}
