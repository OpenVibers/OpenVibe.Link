// Package egress carries one person's cloud browsing through their own paired Link.
package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/link"
)

type Tokens interface {
	Token(context.Context) (credentials.Secret, error)
}
type Client struct {
	Base   string
	Tokens Tokens
	HTTP   *http.Client
}
type Plan struct {
	Mode       string   `json:"mode"`
	Session    string   `json:"session_id"`
	Credential string   `json:"credential"`
	Device     string   `json:"device"`
	DeviceName string   `json:"device_name"`
	Relay      string   `json:"relay_url"`
	Enabled    bool     `json:"egress_via_link"`
	Offline    string   `json:"offline_choice"`
	Cap        int64    `json:"monthly_bytes"`
	Excluded   []string `json:"excluded_sites"`
	Routes     []Route  `json:"routes"`
	// StableCredentials is Network's word that reading this desk's plan again hands back the same session and
	// credential for an unchanged assignment (Network#1572). Without it (Network main issues a new credential and
	// replaces the old on every read) a running desk does not re-read a plan that holds a link credential. Off unless
	// Network sends it.
	StableCredentials bool `json:"stable_credentials"`
}

// Route sends one site (and its subdomains) through a chosen device, whatever the plan's main mode says.
type Route struct {
	Site       string `json:"site"`
	Via        string `json:"via"`
	Mode       string `json:"mode"`
	Device     string `json:"device"`
	DeviceName string `json:"device_name"`
	Relay      string `json:"relay_url"`
	Session    string `json:"session_id"`
	Credential string `json:"credential"`
}
type Grant struct {
	Session string `json:"session_id"`
	Link    string `json:"link_id"`
	// Node is the name Network's open reply uses (server/link/egress.js open); Link is kept for older replies.
	Node       string      `json:"node_id"`
	Expires    int64       `json:"expires_at"`
	Cap        int64       `json:"monthly_bytes"`
	Enabled    bool        `json:"egress_via_link"`
	Excluded   []string    `json:"excluded_sites"`
	SiteRoutes []SiteRoute `json:"site_routes"`
	// Route and Allow are a route credential's recheck (Network server/link/routing.js recheck): the route asked and
	// the one host and port it may reach. A desk session never has them.
	Route string       `json:"route"`
	Allow []RouteAllow `json:"allow"`
}

// RouteAllow is one host name and its ports, as Network answers a route credential's recheck.
type RouteAllow struct {
	Host  string `json:"host"`
	Ports []int  `json:"ports"`
}

// SiteRoute is one stored per-site rule, as Network returns it in settings and grant replies.
type SiteRoute struct {
	Site string `json:"site"`
	Via  string `json:"via"`
}

// Device is the exit the grant was opened for, under either spelling. 12-13: only link_id was read, Network's reply
// says node_id, so every session was refused on the person's computer and every desk page failed with
// ERR_TUNNEL_CONNECTION_FAILED.
func (g Grant) Device() string {
	if g.Node != "" {
		return g.Node
	}
	return g.Link
}

func NewClient(c *credentials.Credentials) *Client {
	return &Client{Base: strings.TrimRight(c.Network, "/"), Tokens: link.NewTokenSourceFor(c, nil, "openvibe-link/egress", "openvibe.network")}
}
func (c *Client) Call(ctx context.Context, method, path string, body, out any, authenticated bool) error {
	var data io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		data = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, data)
	if err != nil {
		return errors.New("browsing connection unavailable")
	}
	req.Header.Set("Content-Type", "application/json")
	if authenticated {
		token, err := c.Tokens.Token(ctx)
		if err != nil {
			return errors.New("computer sign-in unavailable")
		}
		req.Header.Set("Authorization", "Bearer "+token.Reveal())
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("browsing connection unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return errors.New("browsing connection refused")
	}
	if out == nil {
		return nil
	}
	// A full plan carries up to 100 site routes with relay URLs and credentials (a valid one is ~40 KiB);
	// the cap stays finite so a hostile reply cannot grow without bound.
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
func (c *Client) Open(ctx context.Context, session, credential, node string) (Grant, error) {
	var grant Grant
	err := c.Call(ctx, "POST", "/api/v1/link-egress/open", map[string]string{"session_id": session, "credential": credential, "link_id": node}, &grant, false)
	// Network refuses a disabled main session itself; a per-site route session opens while the main
	// switch is off, so Enabled is not re-checked here. The session, the exit node (under either
	// reply spelling) and the expiry must still be exactly what was asked for.
	if err == nil && (grant.Session != session || grant.Device() != node || grant.Expires <= time.Now().UnixMilli() || grant.Route != "" || len(grant.Allow) > 0) {
		err = errors.New("browsing connection refused")
	}
	return grant, err
}

// OpenRoute rechecks a route credential with Network, naming its route: the answer must be this session on this
// machine, unexpired, for this route, with exactly one host and one port (validRouteGrant).
func (c *Client) OpenRoute(ctx context.Context, session, credential, node, route string) (Grant, error) {
	var grant Grant
	err := c.Call(ctx, "POST", "/api/v1/link-egress/open", map[string]string{"session_id": session, "credential": credential, "link_id": node, "route": route}, &grant, false)
	if err == nil && (grant.Session != session || grant.Device() != node || grant.Expires <= time.Now().UnixMilli() || !validRouteGrant(grant, route)) {
		err = errors.New("route connection refused")
	}
	return grant, err
}
func validRelay(relay, credential string) bool {
	u, err := url.Parse(relay)
	return err == nil && u.Scheme == "wss" && strings.HasSuffix(u.Hostname(), ".openvibe.link") && u.Port() == "" && u.User == nil && u.Path == "/__ov_egress" && u.RawQuery == "" && len(credential) == 43
}

// validatePlan refuses malformed desk plans whole (Link#257 FIX 3): unknown
// modes, duplicate or malformed sites, link routes without a session/relay,
// direct/wait routes still carrying relay credentials, empty excluded entries.
func validatePlan(p *Plan) error {
	invalid := errors.New("invalid browsing connection")
	switch p.Mode {
	case "", "link", "direct", "wait":
	default:
		return invalid
	}
	if p.Cap < 0 {
		return invalid
	}
	if p.Mode == "link" && (p.Session == "" || !validRelay(p.Relay, p.Credential)) {
		return invalid
	}
	switch p.Offline {
	case "", "openvibe", "wait", "direct":
	default:
		return invalid
	}
	validSite := func(site string) bool {
		s := normalizeHost(site)
		return s != "" && !strings.ContainsAny(s, " \t\r\n/:?#@") && !strings.HasPrefix(s, ".")
	}
	for _, s := range p.Excluded {
		if !validSite(s) {
			return invalid
		}
	}
	seen := map[string]bool{}
	for _, route := range p.Routes {
		site := normalizeHost(route.Site)
		if !validSite(route.Site) || seen[site] {
			return invalid
		}
		seen[site] = true
		switch route.Mode {
		case "link":
			if route.Session == "" || !validRelay(route.Relay, route.Credential) {
				return invalid
			}
		case "direct", "wait":
			if route.Session != "" || route.Credential != "" || route.Relay != "" {
				return invalid
			}
		default:
			return invalid
		}
	}
	return nil
}

// ErrWaiting is Desk's answer for a valid plan that has nothing to serve until the computer is
// back. The plan returned with it is valid: a running desk adopts it instead of keeping old routes.
var ErrWaiting = errors.New("waiting for your computer")

func (c *Client) Desk(ctx context.Context, desk string) (Plan, error) {
	var p Plan
	err := c.Call(ctx, "GET", "/api/v1/link/self/egress/desks/"+url.PathEscape(desk), nil, &p, true)
	if err != nil {
		return p, err
	}
	if err := validatePlan(&p); err != nil {
		return p, err
	}
	if p.Mode == "wait" {
		// Waiting must not abort the desk when an explicit direct path can still load: an excluded
		// site or a direct route is served by the Bridge without any computer. Only a plan with no
		// direct coverage at all is still "waiting for your computer".
		servable := len(p.Excluded) > 0
		for _, route := range p.Routes {
			if route.Mode == "direct" {
				servable = true
			}
		}
		if !servable {
			return p, ErrWaiting
		}
	}
	for _, route := range p.Routes {
		if route.Mode == "link" && !validRelay(route.Relay, route.Credential) {
			return p, errors.New("invalid browsing connection")
		}
	}
	if p.Mode == "direct" || p.Mode == "wait" {
		return p, nil
	}
	if p.Mode != "link" || !validRelay(p.Relay, p.Credential) {
		return p, errors.New("invalid browsing connection")
	}
	return p, nil
}
