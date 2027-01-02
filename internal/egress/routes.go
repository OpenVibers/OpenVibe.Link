package egress

import (
	"context"
	"errors"
	"math"
	"net"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Routes is this machine carrying other people's OpenVibe route connections (Network docs/routes.md, plan routes R4):
// one host and one port per credential, exactly as Network's recheck answers them, public addresses only.
// A person's machine carries nothing until both switches are on, this machine's (config `routes`) and My machines'
// on openvibe.network, and stops when the month's allowance is used. A machine no person owns (Network's heartbeat
// answers routes_only) carries route connections only, never a person's browsing.
type Routes struct {
	on    atomic.Bool
	mu    sync.Mutex
	only  bool  // Network said routes_only
	known bool  // Network answered a heartbeat, so the allowance below is its word
	cap   int64 // the owner's monthly allowance in bytes; unlimited on a machine no person owns
	open  int
}

// NewRoutes is the carriage with this machine's switch.
func NewRoutes(on bool) *Routes {
	r := &Routes{}
	r.on.Store(on)
	return r
}

// SetOn is this machine's switch. Off refuses new route connections and ends open ones at their next check.
func (r *Routes) SetOn(on bool) {
	if r != nil {
		r.on.Store(on)
	}
}

func (r *Routes) On() bool { return r != nil && r.on.Load() }

// Only reports whether this machine carries route connections and nothing else.
func (r *Routes) Only() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.only
}

// heard keeps what Network's egress heartbeat answered: { routes_only: true } or the person's settings.
func (r *Routes) heard(answer heartbeatAnswer) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case answer.RoutesOnly:
		r.only, r.known, r.cap = true, true, math.MaxInt64
	case answer.Cap != nil && *answer.Cap >= 0:
		r.only, r.known, r.cap = false, true, *answer.Cap
	default:
		r.known = false
	}
}

// allowance is the month's cap for route bytes, or -1 (refused) until Network has answered a heartbeat.
func (r *Routes) allowance() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.known {
		return -1
	}
	return r.cap
}

func (r *Routes) opened(d int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.open += d
}

type heartbeatAnswer struct {
	RoutesOnly bool   `json:"routes_only"`
	Cap        *int64 `json:"monthly_bytes"`
}

// RouteStatus is the Routes part of `openvibe-link status`: whether this machine carries route connections, how many
// are open now and how many bytes they used this month. It names no route, site or caller.
type RouteStatus struct {
	On         bool  `json:"on"`
	Only       bool  `json:"routes_only,omitempty"`
	Open       int   `json:"open"`
	MonthBytes int64 `json:"month_bytes"`
}

func (r *Routes) status(b *Budget) *RouteStatus {
	if r == nil || b == nil {
		return nil
	}
	s := &RouteStatus{On: r.On(), Only: r.Only(), MonthBytes: b.RouteUsage()}
	r.mu.Lock()
	defer r.mu.Unlock()
	s.Open = r.open
	return s
}

var routeName = regexp.MustCompile(`^[a-z0-9]+(?:[.-][a-z0-9]+)*$`)
var hostName = regexp.MustCompile(`^[a-z0-9-]+(?:\.[a-z0-9-]+)*$`)

// validRouteGrant: Network's recheck names the route asked, and exactly one host name (never an address or a pattern)
// with exactly one port. Anything else carries nothing.
func validRouteGrant(g Grant, route string) bool {
	if g.Route != route || len(g.Allow) != 1 || len(g.Allow[0].Ports) != 1 {
		return false
	}
	host, port := normalizeHost(g.Allow[0].Host), g.Allow[0].Ports[0]
	return hostName.MatchString(host) && net.ParseIP(host) == nil && port > 0 && port < 65536
}

// routeAllowed: the address asked is exactly the host and port Network answered for this credential.
func routeAllowed(g Grant, address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || len(g.Allow) != 1 || len(g.Allow[0].Ports) != 1 {
		return false
	}
	return normalizeHost(host) == normalizeHost(g.Allow[0].Host) && port == strconv.Itoa(g.Allow[0].Ports[0])
}

// RouteDial is PublicDial for the one port a route credential names: the same lookup on this machine, the same
// public-only check of every address, and the looked-up address is the one connected to.
func RouteDial(ctx context.Context, address string) (net.Conn, error) {
	return pinnedDial(ctx, address, false, net.DefaultResolver.LookupIPAddr, (&net.Dialer{Timeout: 10 * time.Second}).DialContext)
}

var errRoutesOff = errors.New("route connections are off on this machine")
