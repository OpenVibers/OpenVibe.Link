// Package analytics is the OpenVibe.Link client for the network's analytics ingest
// (plan-analytics-1219): it builds the shared analytics event and posts batches to
// the ingest endpoint with the installation's bearer token.
package analytics

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	maxEvents    = 100
	maxBodyBytes = 256 << 10
	maxSafeInt   = int64(9007199254740991)
	timeLayout   = "2006-01-02T15:04:05.000"
)

var (
	hostRE     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*\.[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	uuidRE     = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	countryRE  = regexp.MustCompile(`^[A-Z]{2}$`)
	visitorRE  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	accountRE  = regexp.MustCompile(`^usr_[0-9A-HJKMNP-TV-Z]{26}$`)
	utmValueRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_+-]{0,99}$`)
	kindSet    = map[string]bool{"page": true, "api": true, "asset": true, "websocket": true, "feed": true, "beacon": true}
	classSet   = map[string]bool{"browser": true, "link": true, "android": true, "cli": true, "api_key": true, "agent": true, "bot": true, "unknown": true}
	deviceSet  = map[string]bool{"desktop": true, "mobile": true, "tablet": true, "other": true, "unknown": true}
	methodSet  = map[string]bool{"ACL": true, "BIND": true, "CHECKOUT": true, "CONNECT": true, "COPY": true, "DELETE": true, "GET": true,
		"HEAD": true, "LINK": true, "LOCK": true, "M-SEARCH": true, "MERGE": true, "MKACTIVITY": true, "MKCALENDAR": true,
		"MKCOL": true, "MOVE": true, "NOTIFY": true, "OPTIONS": true, "OTHER": true, "PATCH": true, "POST": true,
		"PROPFIND": true, "PROPPATCH": true, "PURGE": true, "PUT": true, "QUERY": true, "REBIND": true, "REPORT": true,
		"SEARCH": true, "SOURCE": true, "SUBSCRIBE": true, "TRACE": true, "UNBIND": true, "UNLINK": true, "UNLOCK": true,
		"UNSUBSCRIBE": true}
	utmKeys = map[string]bool{"source": true, "medium": true, "campaign": true, "term": true, "content": true}
)

// Event is one analytics event, with the exact field set the ingest validator
// requires (all 18 fields are always sent; nullable fields travel as null).
type Event struct {
	ID           string            `json:"id"`
	Time         string            `json:"time"`
	Site         string            `json:"site"`
	Route        string            `json:"route"`
	Method       string            `json:"method"`
	Status       int               `json:"status"`
	DurationMS   int64             `json:"duration_ms"`
	Bytes        int64             `json:"bytes"`
	Kind         string            `json:"kind"`
	ClientClass  string            `json:"client_class"`
	DeviceClass  string            `json:"device_class"`
	Anonymous    bool              `json:"anonymous"`
	ReferrerHost *string           `json:"referrer_host"`
	UTM          map[string]string `json:"utm"`
	Country      *string           `json:"country"`
	Visitor      *string           `json:"visitor"`
	Session      *string           `json:"session"`
	Account      *string           `json:"account"`
}

func formatTime(t time.Time) string {
	return t.UTC().Format(timeLayout) + "Z"
}

func validHost(host string) bool {
	return len(host) > 0 && len(host) <= 253 && hostRE.MatchString(host)
}

func validRoute(route string) bool {
	if len(route) == 0 || len(route) > 200 || route[0] != '/' || (len(route) > 1 && route[1] == '/') {
		return false
	}
	for _, c := range route[1:] {
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || strings.ContainsRune("/@_.:{}*+-", c) {
			continue
		}
		return false
	}
	return true
}

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return string(out[:]), nil
}

// NewEvent builds a Link page event for the site and route at the given time.
func NewEvent(site, route string, at time.Time) (Event, error) {
	if !validHost(site) {
		return Event{}, errors.New("analytics: invalid site")
	}
	if !validRoute(route) {
		return Event{}, errors.New("analytics: invalid route")
	}
	id, err := newUUID()
	if err != nil {
		return Event{}, err
	}
	return Event{
		ID: id, Time: formatTime(at), Site: site, Route: route, Method: "GET", Status: 200,
		Kind: "page", ClientClass: "link", DeviceClass: "desktop", UTM: map[string]string{},
	}, nil
}

// Validate checks the event against the ingest contract before it is sent.
func (e Event) Validate() error {
	if !uuidRE.MatchString(e.ID) {
		return errors.New("analytics: invalid event id")
	}
	if t, err := time.Parse(time.RFC3339Nano, e.Time); err != nil || formatTime(t) != e.Time {
		return errors.New("analytics: invalid event time")
	}
	if !validHost(e.Site) {
		return errors.New("analytics: invalid site")
	}
	if !validRoute(e.Route) {
		return errors.New("analytics: invalid route")
	}
	if !methodSet[e.Method] {
		return errors.New("analytics: invalid method")
	}
	if e.Status < 100 || e.Status > 599 {
		return errors.New("analytics: invalid status")
	}
	if e.DurationMS < 0 || e.DurationMS > 7*24*60*60*1000 {
		return errors.New("analytics: invalid duration")
	}
	if e.Bytes < 0 || e.Bytes > maxSafeInt {
		return errors.New("analytics: invalid bytes")
	}
	if !kindSet[e.Kind] {
		return errors.New("analytics: invalid kind")
	}
	if !classSet[e.ClientClass] {
		return errors.New("analytics: invalid client class")
	}
	if !deviceSet[e.DeviceClass] {
		return errors.New("analytics: invalid device class")
	}
	for k, v := range e.UTM {
		if !utmKeys[k] || !utmValueRE.MatchString(v) {
			return fmt.Errorf("analytics: invalid utm %q", k)
		}
	}
	if e.ReferrerHost != nil && !validHost(*e.ReferrerHost) {
		return errors.New("analytics: invalid referrer host")
	}
	if e.Country != nil && (!countryRE.MatchString(*e.Country) || *e.Country == "XX") {
		return errors.New("analytics: invalid country")
	}
	if e.Visitor != nil && !visitorRE.MatchString(*e.Visitor) {
		return errors.New("analytics: invalid visitor")
	}
	if e.Session != nil && !uuidRE.MatchString(*e.Session) {
		return errors.New("analytics: invalid session")
	}
	if e.Account != nil && !accountRE.MatchString(*e.Account) {
		return errors.New("analytics: invalid account")
	}
	if e.Anonymous && (e.Visitor != nil || e.Session != nil || e.Account != nil || e.ReferrerHost != nil || len(e.UTM) > 0) {
		return errors.New("analytics: anonymous event carries identifying fields")
	}
	return nil
}

// Client posts event batches to one ingest endpoint with one bearer token.
type Client struct {
	endpoint string
	token    string
	http     *http.Client
}

// NewClient prepares an ingest client for an https endpoint (http only for loopback in tests).
func NewClient(endpoint, token string, httpClient *http.Client) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path == "" || u.Path == "/" {
		return nil, errors.New("analytics: invalid ingest endpoint")
	}
	loopback := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	if u.Scheme != "https" && !(loopback && u.Scheme == "http") {
		return nil, errors.New("analytics: ingest endpoint must be https")
	}
	if token == "" || strings.ContainsAny(token, " \t\r\n") || len(token) > 4096 {
		return nil, errors.New("analytics: invalid token")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	copied := *httpClient
	copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{endpoint: u.String(), token: token, http: &copied}, nil
}

// Send validates and posts 1..100 events; the ingest answers 202 Accepted.
func (c *Client) Send(ctx context.Context, events ...Event) error {
	if len(events) == 0 || len(events) > maxEvents {
		return errors.New("analytics: batch size must be 1 to 100")
	}
	batch := make([]Event, len(events))
	for i, e := range events {
		if err := e.Validate(); err != nil {
			return err
		}
		if e.UTM == nil {
			e.UTM = map[string]string{}
		}
		batch[i] = e
	}
	body, err := json.Marshal(struct {
		Events []Event `json:"events"`
	}{Events: batch})
	if err != nil || len(body) > maxBodyBytes {
		return errors.New("analytics: event batch too large")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("analytics: could not build request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return errors.New("analytics: ingest request failed")
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode != http.StatusAccepted {
		return fmt.Errorf("analytics: ingest answered %d", res.StatusCode)
	}
	return nil
}
