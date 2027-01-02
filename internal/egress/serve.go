package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/connect"
	"github.com/OpenVibers/OpenVibe.Link/internal/credentials"
	"github.com/OpenVibers/OpenVibe.Link/internal/link"
)

// Serve exposes no public listening port. Connect owns the authenticated incoming byte pipe.
// act (may be nil) records whether the relay reaches this computer and what it carried; routes (may be nil) is its
// carriage of route connections.
func Serve(ctx context.Context, creds *credentials.Credentials, stateDir string, act *Activity, routes *Routes) error {
	if creds == nil || !creds.NetworkPaired() {
		return nil
	}
	budget, err := NewBudget(filepath.Join(stateDir, "link-egress-usage.json"))
	if err != nil {
		// a damaged file and one that cannot be read at all (its raw error names the path) say the same plain words
		return errors.New("browsing usage could not be read")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	client := NewClient(creds)
	act.attach(routes, budget)
	server := &http.Server{Handler: &Endpoint{Client: client, Link: creds.Principal, Budget: budget, Pause: Paused, Activity: act, Routes: routes}, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 8 << 10}
	go server.Serve(listener)
	defer server.Close()
	networkToken, err := client.Tokens.Token(ctx)
	if err != nil {
		return errors.New("computer sign-in unavailable")
	}
	connectTokens := link.NewTokenSourceFor(creds, nil, "openvibe-link/egress", link.ConnectAudience)
	token, err := connectTokens.Token(ctx)
	if err != nil {
		return errors.New("computer sign-in unavailable")
	}
	data, _ := json.Marshal(map[string]any{"port": listener.Addr().(*net.TCPAddr).Port, "network_token": networkToken.Reveal()})
	req, _ := http.NewRequestWithContext(ctx, "POST", "https://connect.openvibe.link/api/v1/link/egress-share", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token.Reveal())
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return errors.New("Link connection unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("Link connection refused")
	}
	var result struct {
		Share connect.LinkShare `json:"share"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&result); err != nil {
		return errors.New("invalid Link connection")
	}
	relayURL := "wss://" + result.Share.Host + "/__ov_egress"
	relay := &relayState{act: act, routes: routes}
	heartbeat := func() { relay.heartbeat(ctx, client, relayURL) }
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				heartbeat()
			}
		}
	}()
	return connect.Run(ctx, connect.Share{ID: result.Share.ID, Port: listener.Addr().(*net.TCPAddr).Port}, connect.Options{
		LocalHost: "127.0.0.1", LinkToken: func(ctx context.Context) (string, error) { t, e := connectTokens.Token(ctx); return t.Reveal(), e },
		OnReady:      func(connect.Ready) { relay.connected(); go heartbeat() },
		OnDisconnect: relay.disconnected,
	})
}

// NotAccepted is the status while the relay reaches this computer but Network has not taken its address.
const NotAccepted = "OpenVibe's network did not accept this computer's connection"

// relayState is whether cloud desks can be sent here: the relay reaches this computer and Network took its address
// (the heartbeat). Network routes a desk here only after a heartbeat it accepted, so a hello from the relay alone is
// not ready, a refused or failed heartbeat is not ready, and an answer that comes back after the relay dropped (or
// reconnected) changes nothing.
type relayState struct {
	mu     sync.Mutex
	act    *Activity
	routes *Routes
	up     bool
	gen    uint64
}

func (r *relayState) connected() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.up, r.gen = true, r.gen+1
	r.act.setReady(false, "waiting for OpenVibe's network to take this computer's connection")
}

func (r *relayState) disconnected() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.up, r.gen = false, r.gen+1
	r.act.setReady(false, "")
}

func (r *relayState) heartbeat(ctx context.Context, client *Client, relayURL string) {
	r.mu.Lock()
	up, gen := r.up, r.gen
	r.mu.Unlock()
	if !up {
		return
	}
	// Network answers a person's settings, or { routes_only: true } for a machine no person owns (routing.js).
	var answer heartbeatAnswer
	err := client.Call(ctx, "PUT", "/api/v1/link/self/egress/heartbeat", map[string]string{"relay_url": relayURL}, &answer, true)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.up || r.gen != gen {
		return
	}
	if err != nil {
		r.routes.heard(heartbeatAnswer{})
		r.act.setReady(false, NotAccepted)
		return
	}
	r.routes.heard(answer)
	r.act.setReady(true, "")
}

// A transient service failure retries without taking down the person's Link. Errors contain no response bodies.
// act (the caller's own, may be nil) is what `openvibe-link status` shows once this machine offers its connection.
func Run(ctx context.Context, creds *credentials.Credentials, stateDir string, act *Activity, routes *Routes) {
	if creds == nil || !creds.NetworkPaired() {
		return
	}
	for {
		act.setReady(false, plainProblem(Serve(ctx, creds, stateDir, act, routes)))
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func IsCloudDesk(name string) bool { return strings.HasPrefix(name, "desk-s") && len(name) == 22 }
