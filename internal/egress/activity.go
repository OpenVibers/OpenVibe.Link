package egress

import (
	"sync"
	"time"
)

// Activity is what this computer's browsing exit really did since Link started: whether OpenVibe's relay reaches it,
// how many connections a site answered through it, and the last refusal with its reason. An online machine and a
// checked switch do not prove a page came through this computer (12-13: QA's desk stayed on Starting while the machine
// showed online); this does. A page that loads on a cloud desk while nothing is carried here came another way (the
// offline choice, OpenVibe's address, or a site exception). It holds no session id, credential or destination.
type Activity struct {
	mu          sync.Mutex
	Now         func() time.Time
	ready       bool
	problem     string
	carried     int64
	refused     int64
	lastCarried time.Time
	lastRefused time.Time
	lastReason  string
	routes      *Routes
	budget      *Budget
}

// ActivityStatus is the Browsing part of `openvibe-link status`.
type ActivityStatus struct {
	// State is "ready" (the relay reaches this computer), "not ready" or "off".
	State         string `json:"state"`
	Problem       string `json:"problem,omitempty"`
	Carried       int64  `json:"carried"`
	LastCarriedAt string `json:"last_carried_at,omitempty"`
	Refused       int64  `json:"refused"`
	LastRefusedAt string `json:"last_refused_at,omitempty"`
	LastRefused   string `json:"last_refused,omitempty"`
	// Routes is this machine carrying other people's route connections; nil where it cannot.
	Routes *RouteStatus `json:"routes,omitempty"`
}

// The refusal reasons, in the owner's words.
const (
	RefusedNotConfirmed = "OpenVibe did not confirm the session"
	RefusedPaused       = "paused (on battery or a metered connection)"
	RefusedLimit        = "the month's limit is used"
	RefusedSite         = "the site is not allowed or did not answer"
	RefusedRoutesOff    = "route connections are off on this machine"
	RefusedRoutesOnly   = "this machine carries route connections only"
)

// attach is the route carriage and usage file whose state Status shows.
func (a *Activity) attach(r *Routes, b *Budget) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.routes, a.budget = r, b
}

func (a *Activity) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Activity) setReady(ready bool, problem string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ready, a.problem = ready, problem
}

// Carried counts one connection whose site answered through this computer (its first bytes reached the desk).
func (a *Activity) Carried() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.carried++
	a.lastCarried = a.now()
}

// Refused counts one connection this computer did not carry, and why.
func (a *Activity) Refused(reason string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refused++
	a.lastRefused, a.lastReason = a.now(), reason
}

func (a *Activity) Status() ActivityStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := ActivityStatus{State: "not ready", Problem: a.problem, Carried: a.carried, Refused: a.refused, LastRefused: a.lastReason, Routes: a.routes.status(a.budget)}
	if a.ready {
		s.State, s.Problem = "ready", ""
	} else if s.Problem == "" {
		s.Problem = "connecting to OpenVibe's relay"
	}
	if !a.lastCarried.IsZero() {
		s.LastCarriedAt = a.lastCarried.UTC().Format(time.RFC3339)
	}
	if !a.lastRefused.IsZero() {
		s.LastRefusedAt = a.lastRefused.UTC().Format(time.RFC3339)
	}
	return s
}

// plainProblem keeps only Serve's own plain errors; anything else (which could carry an address) is "reconnecting".
func plainProblem(err error) string {
	if err != nil {
		switch m := err.Error(); m {
		case "computer sign-in unavailable", "Link connection unavailable", "Link connection refused", "invalid Link connection", "browsing usage could not be read":
			return m
		}
	}
	return "reconnecting to OpenVibe's relay"
}
