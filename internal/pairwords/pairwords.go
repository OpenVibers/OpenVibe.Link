// Package pairwords reads the public, explanatory pairing notice for display only.
// It has no authority over pairing, credentials, device permissions or switches.
package pairwords

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const OfficialOrigin = "https://openvibe.network"
const endpoint = OfficialOrigin + "/api/v1/machines/pairing-words"

var displayIDPattern = regexp.MustCompile(`^dev_[0-9A-HJKMNP-TV-Z]{26}$`)

type Link struct {
	Switch string `json:"switch"`
	Text   string `json:"text"`
	Href   string `json:"href"`
}

type Notice struct {
	Text  string `json:"text"`
	Links []Link `json:"links"`
}

// Read retrieves a public explanation, without a session, at the fixed public origin.
func Read(ctx context.Context, displayID string) (Notice, error) {
	return read(ctx, displayID, http.DefaultTransport)
}

func read(ctx context.Context, displayID string, transport http.RoundTripper) (Notice, error) {
	u, _ := url.Parse(endpoint)
	if displayIDPattern.MatchString(displayID) {
		q := u.Query()
		q.Set("machine", displayID)
		u.RawQuery = q.Encode()
	} else {
		displayID = ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Notice{}, err
	}
	client := &http.Client{
		Transport:     transport,
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Do(req)
	if err != nil {
		return Notice{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Notice{}, errors.New("pairing explanation unavailable")
	}
	const maxBytes = 16 << 10
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil || len(body) > maxBytes {
		return Notice{}, errors.New("pairing explanation incomplete")
	}
	var n Notice
	if err := json.Unmarshal(body, &n); err != nil || strings.TrimSpace(n.Text) == "" || strings.ContainsFunc(n.Text, unicode.IsControl) {
		return Notice{}, errors.New("pairing explanation invalid")
	}
	// A bad optional link never prevents the sentence itself from being read.
	links := n.Links[:0]
	const hub = "https://openvibe.link/machines"
	for _, l := range n.Links {
		if l.Text == "" || !strings.Contains(n.Text, l.Text) {
			continue
		}
		var target string
		switch l.Switch {
		case "internet":
			target = "https://openvibe.link/#browsing"
		case "files":
			target = hub
			if displayID != "" {
				target += "#machine-" + displayID + "-you"
			}
		case "sharing":
			target = hub
			if displayID != "" {
				target += "#machine-" + displayID + "-others"
			}
		}
		if target != "" && (l.Href == target || ((l.Switch == "files" || l.Switch == "sharing") && l.Href == hub)) {
			links = append(links, l)
		}
	}
	n.Links = links
	return n, nil
}

func printNotice(w io.Writer, n Notice, err error) {
	if err != nil || strings.TrimSpace(n.Text) == "" {
		fmt.Fprintln(w, "Pairing explanation unavailable; review your privacy and sharing settings.")
		return
	}
	fmt.Fprintln(w, n.Text)
	for _, link := range n.Links {
		fmt.Fprintf(w, "  %s: %s\n", link.Text, link.Href)
	}
}

// Print says the complete line and its links on a plain terminal.
func Print(ctx context.Context, w io.Writer, displayID string) {
	n, err := Read(ctx, displayID)
	printNotice(w, n, err)
}
