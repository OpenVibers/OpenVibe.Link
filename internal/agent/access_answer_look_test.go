package agent

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
)

// TestAnsweredAccessRequestStaysAnswered: the owner answers a request while a look at the list is on its way, and that look
// read the list before the answer was written. The late look must not put the answered request back on the list under a
// new id: the tray would show it waiting again and either button would only find "already settled" at Network.
func TestAnsweredAccessRequestStaysAnswered(t *testing.T) {
	const me, id = "lnk_self0001", "req_01J8Z4M2Q0R7T9YV3K6N8P1W2Z"
	var mu sync.Mutex
	status := "pending"
	var looks, answers atomic.Int32
	read, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/answer") {
			answers.Add(1)
			mu.Lock()
			if status != "pending" {
				mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"code":"link_access.already_answered"}`)
				return
			}
			status = "denied"
			mu.Unlock()
			_, _ = io.WriteString(w, `{"request":{"id":"`+id+`","status":"denied"},"grant":null}`)
			return
		}
		mu.Lock()
		seen := status
		mu.Unlock()
		body := `{"requests":[{"id":"` + id + `","from_principal":"lnk_other","to_principal":"` + me + `","scopes":["send"],"status":"` + seen + `"}]}`
		if looks.Add(1) == 2 {
			close(read) // this look has read the list; its answer is still on the way
			<-release
		}
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	freeLook := sync.OnceFunc(func() { close(release) })
	defer freeLook() // a failed check must not leave the held look (and server.Close) waiting
	n := &Agent{accessClient: &access.Client{Origin: server.URL, Tokens: meshTokens{}}, opt: Options{Creds: &credentials.Credentials{Principal: me}},
		approvals: map[string]Approval{}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.refreshAccessRequests(context.Background())
	waiting := func() (Approval, bool) {
		n.mu.Lock()
		defer n.mu.Unlock()
		a, ok := n.approvals[id]
		return a, ok
	}
	asked, ok := waiting()
	if !ok {
		t.Fatal("the request is not on the list")
	}
	late := make(chan struct{})
	go func() { defer close(late); n.refreshAccessRequests(context.Background()) }()
	<-read
	if err := n.answerAccessApproval(asked, false); err != nil {
		t.Fatal(err)
	}
	freeLook()
	<-late
	if again, ok := waiting(); ok {
		t.Fatalf("an answered request waits again under id %q (it was %q)", again.ID, asked.ID)
	}
	// A look that began after the answer reads Network as it is now, and the request stays off the list.
	n.refreshAccessRequests(context.Background())
	if _, ok := waiting(); ok {
		t.Fatal("the answered request came back at the next look")
	}
	if got := answers.Load(); got != 1 {
		t.Fatalf("answers sent: %d, want 1", got)
	}
}

// TestAccessReplyWithoutListKeepsRequests: Network (or something in front of it) answers a look with 200 but no list: an
// empty body, `{}`, `null`, `{"requests":null}`. That is not "nothing waits": the waiting request keeps its place and its id,
// and only a list that leaves it out takes it off.
func TestAccessReplyWithoutListKeepsRequests(t *testing.T) {
	const me, id = "lnk_self0001", "req_01J8Z4M2Q0R7T9YV3K6N8P1W2Z"
	var mu sync.Mutex
	reply := `{"requests":[{"id":"` + id + `","from_principal":"lnk_other","to_principal":"` + me + `","scopes":["send"],"status":"pending"}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		body := reply
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	answer := func(body string) {
		mu.Lock()
		reply = body
		mu.Unlock()
	}
	n := &Agent{accessClient: &access.Client{Origin: server.URL, Tokens: meshTokens{}}, opt: Options{Creds: &credentials.Credentials{Principal: me}},
		approvals: map[string]Approval{}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	waiting := func() string {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.approvals[id].ID
	}
	n.refreshAccessRequests(context.Background())
	first := waiting()
	if first == "" {
		t.Fatal("the request is not on the list")
	}
	for _, body := range []string{"", "{}", "null", `{"requests":null}`, `{"error":"busy"}`} {
		answer(body)
		n.refreshAccessRequests(context.Background())
		if got := waiting(); got != first {
			t.Fatalf("after a reply of %q the request waits as %q, want %q", body, got, first)
		}
	}
	answer(`{"requests":[]}`)
	n.refreshAccessRequests(context.Background())
	if got := waiting(); got != "" {
		t.Fatalf("a list without the request left it waiting as %q", got)
	}
}
