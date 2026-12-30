package agent

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/access"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
)

// TestAccessLooksDoNotOvertakeEachOther: a look that began before a request was made and is answered late does not take that request off
// the list again. It would come back at the next look under another id, and a Deny pressed in between would find nothing.
func TestAccessLooksDoNotOvertakeEachOther(t *testing.T) {
	const me = "lnk_self0001"
	var looks atomic.Int32
	first := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if looks.Add(1) == 1 {
			close(first)
			time.Sleep(400 * time.Millisecond)
			_, _ = io.WriteString(w, `{"requests":[]}`) // as it was when this look began
			return
		}
		_, _ = io.WriteString(w, `{"requests":[{"id":"req_1","from_principal":"lnk_other","to_principal":"`+me+`","scopes":["send"],"status":"pending"}]}`)
	}))
	defer server.Close()
	n := &Agent{accessClient: &access.Client{Origin: server.URL, Tokens: meshTokens{}}, opt: Options{Creds: &credentials.Credentials{Principal: me}},
		approvals: map[string]Approval{}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	late := make(chan struct{})
	go func() { defer close(late); n.refreshAccessRequests(context.Background()) }()
	<-first
	n.refreshAccessRequests(context.Background())
	waiting := func() string {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.approvals["req_1"].ID
	}
	id := waiting()
	if id == "" {
		t.Fatal("the request is not on the list")
	}
	<-late
	if got := waiting(); got != id {
		t.Fatalf("a late answer changed the list: %q, then %q", id, got)
	}
}
