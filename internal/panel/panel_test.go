package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/mesh"
	"github.com/OpenVibers/OpenVibe.Link/internal/pairwords"
	"github.com/OpenVibers/OpenVibe.Link/internal/restream"
)

const testToken = "test-token-for-the-panel"

func testServer(t *testing.T, opt Options) *Server {
	t.Helper()
	if opt.Token == "" {
		opt.Token = testToken
	}
	srv, err := Listen(opt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

func do(t *testing.T, srv *Server, method, path, token, origin, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if token != "" {
		r.Header.Set("X-Link-Panel", token)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	return w
}

func TestListenIsLoopbackOnly(t *testing.T) {
	srv := testServer(t, Options{State: func() State { return State{} }})
	host, port, err := net.SplitHostPort(srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	if host != "127.0.0.1" || port == "0" || port == "" {
		t.Fatalf("addr %q is not a free loopback port", srv.Addr())
	}
	if srv.Origin() != "http://"+srv.Addr() {
		t.Fatalf("origin %q", srv.Origin())
	}
	if !strings.HasPrefix(srv.URL(), srv.Origin()+"/panel/#t="+testToken) {
		t.Fatalf("url %q", srv.URL())
	}
}

func TestAPIRequiresTheToken(t *testing.T) {
	srv := testServer(t, Options{State: func() State { return State{Machine: &Machine{Name: "here"}} }})
	if w := do(t, srv, http.MethodGet, "/panel/api/state", "", "", ""); w.Code != http.StatusForbidden {
		t.Fatalf("no token: %d", w.Code)
	}
	if w := do(t, srv, http.MethodGet, "/panel/api/state", "wrong-token-wrong-token", "", ""); w.Code != http.StatusForbidden {
		t.Fatalf("wrong token: %d", w.Code)
	}
	w := do(t, srv, http.MethodGet, "/panel/api/state", testToken, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("token: %d %s", w.Code, w.Body)
	}
	var st State
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || st.Machine == nil || st.Machine.Name != "here" {
		t.Fatalf("state: %v %+v", err, st)
	}
}

func TestAPIRequiresItsOwnOrigin(t *testing.T) {
	srv := testServer(t, Options{State: func() State { return State{} }})
	if w := do(t, srv, http.MethodGet, "/panel/api/state", testToken, "https://evil.example", ""); w.Code != http.StatusForbidden {
		t.Fatalf("wrong origin: %d", w.Code)
	}
	w := do(t, srv, http.MethodGet, "/panel/api/state", testToken, srv.Origin(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("own origin: %d", w.Code)
	}
	for k := range w.Header() {
		if strings.HasPrefix(k, "Access-Control-") {
			t.Fatalf("a CORS header was written: %s", k)
		}
	}
}

func TestStaticFilesNeedNoToken(t *testing.T) {
	srv := testServer(t, Options{})
	w := do(t, srv, http.MethodGet, "/panel/", "", "", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "OpenVibe Link") {
		t.Fatalf("index: %d %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("index content type %q", ct)
	}
	for _, p := range []string{"/panel/panel.css", "/panel/panel.js"} {
		if w := do(t, srv, http.MethodGet, p, "", "", ""); w.Code != http.StatusOK {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
}

func TestTestdataAndReadmeAreNotServedNorEmbedded(t *testing.T) {
	srv := testServer(t, Options{})
	for _, p := range []string{"/panel/testdata/state.json", "/panel/README.md", "/panel/panel.go"} {
		if w := do(t, srv, http.MethodGet, p, "", "", ""); w.Code != http.StatusNotFound {
			t.Fatalf("%s answered %d", p, w.Code)
		}
	}
	for _, p := range []string{"ui/testdata/state.json", "ui/README.md"} {
		if _, err := fs.Stat(Assets(), p); err == nil {
			t.Fatalf("%s is embedded; it must not be", p)
		}
	}
	if _, err := fs.Stat(Assets(), "ui/index.html"); err != nil {
		t.Fatalf("index.html is not embedded: %v", err)
	}
}

// The window's JSON contract: a fully filled State has exactly the keys testdata/state.json has.
func TestStateShapeMatchesTheDesign(t *testing.T) {
	raw, err := os.ReadFile("ui/testdata/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]json.RawMessage
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 7, 10, 2, 0, 0, time.UTC)
	full := State{
		Machine:       &Machine{ID: "dev_1", Name: "Workshop desktop", OS: "linux", Online: true, Paused: false, NeedsYou: 1},
		Running:       []Running{{ID: "r_1", Kind: "agent", Title: "t", Detail: "d", StartedAt: now}},
		Capabilities:  []Capability{{ID: "files", Name: "n", Who: "w", On: true}},
		Roles:         []Role{{ID: "codes.worker", Name: "n", State: RoleOn, On: true, Note: "On here"}},
		Shares:        []Share{{Port: 3000, URL: "https://x", ExpiresAt: now}},
		Devices:       []Device{{Name: "d", Kind: "desktop", Online: true, Here: true}},
		GPU:           &GPU{Name: "RTX", VRAMGB: 24, Models: []Model{{Name: "m", TPS: 41, Loaded: true}}},
		EarningsToday: &Earnings{Coins: 120},
		Activity:      []Activity{{At: now, Text: "x"}},
		FirstRun:      true,
		Codes:         &Codes{Agents: []CodesAgent{{ID: "claude-code", Name: "Claude Code", State: "ready"}}, Tasks: []CodesTask{{ID: "t", Title: "t", State: "running", StartedAt: now}}},
		Restream:      &Restream{Source: restream.SourceOpenVibe, Places: []restream.State{{Place: "Twitch", State: "live"}}},
	}
	b, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	gotKeys, wantKeys := keysOf(got), keysOf(want)
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		t.Fatalf("state keys:\n got %v\nwant %v", gotKeys, wantKeys)
	}
}

func keysOf(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestEmptySectionsAreOmitted(t *testing.T) {
	srv := testServer(t, Options{State: func() State { return State{Machine: &Machine{Name: "x"}} }})
	w := do(t, srv, http.MethodGet, "/panel/api/state", testToken, "", "")
	for _, k := range []string{"running", "capabilities", "roles", "shares", "devices", "gpu", "earnings_today", "activity"} {
		if strings.Contains(w.Body.String(), `"`+k+`"`) {
			t.Fatalf("an empty section (%s) was written: %s", k, w.Body)
		}
	}
}

func TestPauseCallsTheKillSwitch(t *testing.T) {
	var calls []bool
	srv := testServer(t, Options{Pause: func(p bool) error { calls = append(calls, p); return nil }})
	if w := do(t, srv, http.MethodPost, "/panel/api/pause", testToken, srv.Origin(), `{"paused":true}`); w.Code != http.StatusOK {
		t.Fatalf("pause: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/pause", testToken, "", `{"paused":false}`); w.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/pause", testToken, "", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("no paused: %d", w.Code)
	}
	if !reflect.DeepEqual(calls, []bool{true, false}) {
		t.Fatalf("calls %v", calls)
	}
}

func TestStopCapabilityAndSharesReachTheDaemon(t *testing.T) {
	stopped, caps, shared, unshared := "", "", 0, 0
	srv := testServer(t, Options{
		Stop:          func(id string) error { stopped = id; return nil },
		SetCapability: func(id string, on bool) error { caps = id; return nil },
		Share:         func(port int) (Share, error) { shared = port; return Share{Port: port}, nil },
		Unshare:       func(port int) error { unshared = port; return nil },
	})
	if w := do(t, srv, http.MethodPost, "/panel/api/running/approval:a1/stop", testToken, "", ""); w.Code != http.StatusOK {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	if stopped != "approval:a1" {
		t.Fatalf("stopped %q", stopped)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/capabilities/files", testToken, "", `{"on":false}`); w.Code != http.StatusOK {
		t.Fatalf("capability: %d %s", w.Code, w.Body)
	}
	if caps != "files" {
		t.Fatalf("capability %q", caps)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/shares", testToken, "", `{"port":3000}`); w.Code != http.StatusOK {
		t.Fatalf("share: %d %s", w.Code, w.Body)
	}
	if shared != 3000 {
		t.Fatalf("shared %d", shared)
	}
	if w := do(t, srv, http.MethodDelete, "/panel/api/shares/3000", testToken, "", ""); w.Code != http.StatusNoContent {
		t.Fatalf("unshare: %d %s", w.Code, w.Body)
	}
	if unshared != 3000 {
		t.Fatalf("unshared %d", unshared)
	}
}

func TestMachineCarriesItsOwnID(t *testing.T) {
	srv := testServer(t, Options{State: func() State { return State{Machine: &Machine{ID: "dev_1", Name: "here"}} }})
	w := do(t, srv, http.MethodGet, "/panel/api/state", testToken, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("state: %d %s", w.Code, w.Body)
	}
	var st State
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || st.Machine == nil || st.Machine.ID != "dev_1" {
		t.Fatalf("machine: %v %s", err, w.Body)
	}
}

func TestCodesTaskStopNeedsTheTokenAndARunningTask(t *testing.T) {
	var stopped string
	srv := testServer(t, Options{CodesStop: func(id string) error {
		if id != "tsk_running" {
			return errors.New("that task is not running on this computer")
		}
		stopped = id
		return nil
	}})
	path := "/panel/api/codes/tasks/tsk_running/stop"
	if w := do(t, srv, http.MethodPost, path, "", "", ""); w.Code != http.StatusForbidden {
		t.Fatalf("no token: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, path, testToken, "https://evil.example", ""); w.Code != http.StatusForbidden {
		t.Fatalf("wrong origin: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/codes/tasks/tsk_unknown/stop", testToken, srv.Origin(), ""); w.Code != http.StatusConflict {
		t.Fatalf("unknown task: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, path, testToken, srv.Origin(), ""); w.Code != http.StatusOK {
		t.Fatalf("running task: %d %s", w.Code, w.Body)
	}
	if stopped != "tsk_running" {
		t.Fatalf("stopped %q", stopped)
	}
}

func TestFirstRunIsRecordedAfterTokenAndUseChecks(t *testing.T) {
	var calls int
	var gotUses []string
	var gotSkip bool
	srv := testServer(t, Options{FirstRun: func(uses []string, skip bool) error {
		calls++
		gotUses, gotSkip = uses, skip
		return nil
	}})

	// Every write has the same rules: the token, and this server's own origin when one is sent.
	if w := do(t, srv, http.MethodPost, "/panel/api/first-run", "", srv.Origin(), `{"uses":["browser"]}`); w.Code != http.StatusForbidden {
		t.Fatalf("no token: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/first-run", testToken, "https://evil.example", `{"uses":["browser"]}`); w.Code != http.StatusForbidden {
		t.Fatalf("wrong origin: %d", w.Code)
	}
	// An unknown use is a typo, not something to record.
	if w := do(t, srv, http.MethodPost, "/panel/api/first-run", testToken, srv.Origin(), `{"uses":["nope"]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown use: %d %s", w.Code, w.Body)
	}
	if calls != 0 {
		t.Fatalf("the daemon was called %d times before a valid answer", calls)
	}

	w := do(t, srv, http.MethodPost, "/panel/api/first-run", testToken, srv.Origin(), `{"uses":["codes","browser"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	var body map[string]bool
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["first_run"] != false {
		t.Fatalf("answer body: %s", w.Body)
	}
	if !reflect.DeepEqual(gotUses, []string{"codes", "browser"}) || gotSkip {
		t.Fatalf("daemon got uses %v skip %v", gotUses, gotSkip)
	}

	if w := do(t, srv, http.MethodPost, "/panel/api/first-run", testToken, srv.Origin(), `{"uses":[],"skip":true}`); w.Code != http.StatusOK || !gotSkip {
		t.Fatalf("skip: %d %s (skip %v)", w.Code, w.Body, gotSkip)
	}
}

func TestFirstRunWithoutAWayToRecordItSaysSo(t *testing.T) {
	bare := testServer(t, Options{})
	if w := do(t, bare, http.MethodPost, "/panel/api/first-run", testToken, "", `{"uses":["vibe"]}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no callback: %d", w.Code)
	}
	refuse := testServer(t, Options{FirstRun: func([]string, bool) error { return errors.New("the answer could not be saved") }})
	w := do(t, refuse, http.MethodPost, "/panel/api/first-run", testToken, "", `{"uses":["vibe"]}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "could not be saved") {
		t.Fatalf("refused: %d %s", w.Code, w.Body)
	}
}

func TestFilesSendEncryptedEnvelope(t *testing.T) {
	var gotTarget, gotEnvelope string
	srv := testServer(t, Options{SendFile: func(target, envelope string) error { gotTarget, gotEnvelope = target, envelope; return nil }})
	w := do(t, srv, http.MethodPost, "/panel/api/files", testToken, "", `{"target_node":"lnk_example","envelope":"Y2lwaGVydGV4dA=="}`)
	if w.Code != http.StatusCreated || gotTarget != "lnk_example" || gotEnvelope != "Y2lwaGVydGV4dA==" {
		t.Fatalf("send: status %d target %q envelope %q body %s", w.Code, gotTarget, gotEnvelope, w.Body)
	}
}

func TestIncomingItemsNeedAnExplicitAcceptOrDecline(t *testing.T) {
	accepted, declined, completed := false, false, false
	srv := testServer(t, Options{
		SendInbox: func() ([]IncomingSend, error) {
			return []IncomingSend{{ID: "snd_0123456789abcdef0123456789abcdef", SenderName: "Desk PC", Bytes: 2048}}, nil
		},
		SendAccept:   func(id string) (string, error) { accepted = id != ""; return "ciphertext", nil },
		SendDecline:  func(id string) error { declined = id != ""; return nil },
		SendComplete: func(id string) error { completed = id != ""; return nil },
	})
	if w := do(t, srv, http.MethodGet, "/panel/api/send/inbox", testToken, "", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Desk PC") || strings.Contains(w.Body.String(), "envelope") {
		t.Fatalf("inbox: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/files/snd_0123456789abcdef0123456789abcdef/accept", testToken, "", "{}"); w.Code != http.StatusOK || !accepted || !strings.Contains(w.Body.String(), "ciphertext") {
		t.Fatalf("accept: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/files/snd_0123456789abcdef0123456789abcdef/complete", testToken, "", "{}"); w.Code != http.StatusNoContent || !completed {
		t.Fatalf("complete: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/files/snd_0123456789abcdef0123456789abcdef/decline", testToken, "", "{}"); w.Code != http.StatusNoContent || !declined {
		t.Fatalf("decline: %d %s", w.Code, w.Body)
	}
}

// The window pauses clipboard sync around a manual clipboard transfer and renews the pause while it works; renewing or
// ending a pause that already ended is a 404, and a call without the token is refused like every other call.
func TestClipboardHoldStartsAndEndsOnlyItsOwnPause(t *testing.T) {
	holds, renewed := map[string]bool{}, 0
	srv := testServer(t, Options{
		SendClipboardHold: func() (string, error) { holds["clh_one"] = true; return "clh_one", nil },
		SendClipboardRenew: func(id string) bool {
			if holds[id] {
				renewed++
			}
			return holds[id]
		},
		SendClipboardRelease: func(id string) bool {
			ok := holds[id]
			delete(holds, id)
			return ok
		},
	})
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold", "", "", "{}"); w.Code != http.StatusForbidden || len(holds) != 0 {
		t.Fatalf("a hold without the token: %d", w.Code)
	}
	w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold", testToken, "", "{}")
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"hold":"clh_one"`) || !holds["clh_one"] {
		t.Fatalf("hold: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodDelete, "/panel/api/send/clipboard-hold/clh_other", testToken, "", ""); w.Code != http.StatusNotFound || !holds["clh_one"] {
		t.Fatalf("another id ended the pause: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_one", "", "", "{}"); w.Code != http.StatusForbidden || renewed != 0 {
		t.Fatalf("a renewal without the token: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_one", testToken, "", "{}"); w.Code != http.StatusNoContent || renewed != 1 {
		t.Fatalf("renew: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_other", testToken, "", "{}"); w.Code != http.StatusNotFound || holds["clh_other"] {
		t.Fatalf("renewing another id: %d", w.Code)
	}
	if w := do(t, srv, http.MethodDelete, "/panel/api/send/clipboard-hold/clh_one", testToken, "", ""); w.Code != http.StatusNoContent || holds["clh_one"] {
		t.Fatalf("release: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodDelete, "/panel/api/send/clipboard-hold/clh_one", testToken, "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("a late release: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_one", testToken, "", "{}"); w.Code != http.StatusNotFound {
		t.Fatalf("a renewal after the release: %d", w.Code)
	}
	if w := do(t, testServer(t, Options{}), http.MethodPost, "/panel/api/send/clipboard-hold", testToken, "", "{}"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a Link without Send: %d", w.Code)
	}
}

// The window's Accept announces its clipboard write in its hold and asks whether it landed; only a 200 with
// "landed": true lets it finish the item. An ended hold is a 404 before the write and a 409 after it, never a yes.
func TestClipboardWriteIsCheckedInItsHold(t *testing.T) {
	marked, landed := map[string]bool{}, false
	srv := testServer(t, Options{
		SendClipboardBefore: func(id string) error {
			if id != "clh_one" {
				return errors.New("this clipboard transfer already ended")
			}
			marked[id] = true
			return nil
		},
		SendClipboardLanded: func(id, text string) (bool, error) {
			if !marked[id] {
				return false, errors.New("this clipboard transfer already ended")
			}
			return landed && text == "hello", nil
		},
	})
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_one/before", "", "", "{}"); w.Code != http.StatusForbidden || marked["clh_one"] {
		t.Fatalf("before without the token: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_old/before", testToken, "", "{}"); w.Code != http.StatusNotFound {
		t.Fatalf("before in an ended hold: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_one/before", testToken, "", "{}"); w.Code != http.StatusNoContent || !marked["clh_one"] {
		t.Fatalf("before: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_one/landed", testToken, "", "{}"); w.Code != http.StatusBadRequest {
		t.Fatalf("landed without text: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_one/landed", testToken, "", `{"text":"hello"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"landed":false`) {
		t.Fatalf("a write that did not land: %d %s", w.Code, w.Body)
	}
	landed = true
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_one/landed", testToken, "", `{"text":"hello"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"landed":true`) {
		t.Fatalf("a write that landed: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_old/landed", testToken, "", `{"text":"hello"}`); w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "landed") {
		t.Fatalf("a check in an ended hold: %d %s", w.Code, w.Body)
	}
	if w := do(t, testServer(t, Options{}), http.MethodPost, "/panel/api/send/clipboard-hold/clh_one/landed", testToken, "", `{"text":"hello"}`); w.Code != http.StatusNotFound {
		t.Fatalf("a Link without Send: %d", w.Code)
	}
}

func TestAPIUnknownPathIs404(t *testing.T) {
	srv := testServer(t, Options{})
	if w := do(t, srv, http.MethodGet, "/panel/api/nope", testToken, "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown: %d", w.Code)
	}
}

// Clipboard sharing and auto-accept are per-machine switches that start off; the window can turn each one on and
// the state it polls says which way it is.
func TestTransferSwitchesStartOffAndCanBeTurnedOn(t *testing.T) {
	clipboard, autoAccept := false, false
	srv := testServer(t, Options{
		State:         func() State { return State{Clipboard: clipboard, AutoAccept: autoAccept} },
		SetClipboard:  func(on bool) error { clipboard = on; return nil },
		SetAutoAccept: func(on bool) error { autoAccept = on; return nil },
	})
	state := func() State {
		w := do(t, srv, http.MethodGet, "/panel/api/state", testToken, "", "")
		if w.Code != http.StatusOK {
			t.Fatalf("state: %d %s", w.Code, w.Body)
		}
		var st State
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := state(); st.Clipboard || st.AutoAccept {
		t.Fatalf("a fresh machine reports clipboard=%v auto_accept=%v, want both off", st.Clipboard, st.AutoAccept)
	}
	for _, call := range []struct{ path string }{{"clipboard"}, {"send/auto-accept"}} {
		if w := do(t, srv, http.MethodPost, "/panel/api/"+call.path, testToken, "", `{"on":true}`); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", call.path, w.Code, w.Body)
		}
	}
	if st := state(); !st.Clipboard || !st.AutoAccept {
		t.Fatalf("the switches did not turn on: clipboard=%v auto_accept=%v", st.Clipboard, st.AutoAccept)
	}
}

// "Your private network" is the same machines and grants as `mesh preview`, read-only: only current grants the
// verifier would take, between this machine and another, with no key, address or token; a failed read is an error the
// window shows, never an empty list.
func TestNetworkListsTheMachinesAndCurrentGrantsReadOnly(t *testing.T) {
	future := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	calls := 0
	dir := mesh.Directory{
		Self:     "lnk_self",
		Machines: []mesh.Machine{{ID: "lnk_self", Name: "This one"}, {ID: "lnk_pi", Name: "Pi"}, {ID: "lnk_nas", Name: "NAS", Online: true}},
		Grants: []mesh.Grant{
			{ID: "grt_out", From: "lnk_self", To: "lnk_nas", Scopes: []string{"send", "agent"}},
			{ID: "grt_in", From: "lnk_nas", To: "lnk_self", Scopes: []string{"screen"}, ExpiresAt: &future},
			{ID: "grt_revoked", From: "lnk_self", To: "lnk_pi", Scopes: []string{"send"}, RevokedAt: &past},
			{ID: "grt_expired", From: "lnk_pi", To: "lnk_self", Scopes: []string{"computer"}, ExpiresAt: &past},
			{ID: "grt_unknown", From: "lnk_pi", To: "lnk_self", Scopes: []string{"admin"}},
			{ID: "grt_others", From: "lnk_pi", To: "lnk_nas", Scopes: []string{"send"}},
			{ID: "grt_stranger", From: "lnk_other", To: "lnk_self", Scopes: []string{"desk"}},
		},
	}
	var fail error
	srv := testServer(t, Options{Network: func() (mesh.Directory, error) { calls++; return dir, fail }})
	if w := do(t, srv, "GET", "/panel/api/network", "", "", ""); w.Code != http.StatusForbidden || calls != 0 {
		t.Fatalf("without the token: %d, %d reads", w.Code, calls)
	}
	w := do(t, srv, "GET", "/panel/api/network", testToken, "", "")
	if w.Code != http.StatusOK || calls != 1 {
		t.Fatalf("network: %d %s", w.Code, w.Body)
	}
	var got Network
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := Network{Machines: []NetworkMachine{
		{ID: "lnk_other", NotListed: true, Grants: []mesh.PeerGrant{{ID: "grt_stranger", Direction: "in", Scopes: []string{"desk"}}}},
		{ID: "lnk_nas", Name: "NAS", Online: true, Grants: []mesh.PeerGrant{
			{ID: "grt_out", Direction: "out", Scopes: []string{"send", "agent"}},
			{ID: "grt_in", Direction: "in", Scopes: []string{"screen"}, ExpiresAt: &future},
		}},
		{ID: "lnk_pi", Name: "Pi", Grants: []mesh.PeerGrant{}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("network:\n got %+v\nwant %+v", got, want)
	}
	if strings.Contains(w.Body.String(), `"host"`) || strings.Contains(w.Body.String(), "This one") {
		t.Fatalf("a proposed name or this machine was listed: %s", w.Body)
	}
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		if w := do(t, srv, method, "/panel/api/network", testToken, "", "{}"); w.Code != http.StatusNotFound {
			t.Fatalf("%s network: %d", method, w.Code)
		}
	}

	fail = errors.New("Network returned an invalid machine list")
	w = do(t, srv, "GET", "/panel/api/network", testToken, "", "")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "invalid machine list") || strings.Contains(w.Body.String(), "machines\"") {
		t.Fatalf("a failed read: %d %s", w.Code, w.Body)
	}
	fail, dir.Self = nil, ""
	if w := do(t, srv, "GET", "/panel/api/network", testToken, "", ""); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "own id") {
		t.Fatalf("without this machine's id: %d %s", w.Code, w.Body)
	}
	if w := do(t, testServer(t, Options{}), "GET", "/panel/api/network", testToken, "", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("without a reader: %d %s", w.Code, w.Body)
	}
}

// Network lists only the newest mesh.GrantListCap grants with a machine, ended ones too, with no next page. At the cap
// the window's read says so on the list and on every machine, so a machine whose current grant was cut off is never
// shown as "Not connected to this computer"; below the cap it is not marked. The Link's own mark counts as well.
func TestNetworkMarksACappedGrantList(t *testing.T) {
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	ended := make([]mesh.Grant, mesh.GrantListCap)
	for i := range ended {
		ended[i] = mesh.Grant{ID: "grt_old", From: "lnk_self", To: "lnk_nas", Scopes: []string{"send"}, RevokedAt: &past}
	}
	dir := mesh.Directory{Self: "lnk_self", Machines: []mesh.Machine{{ID: "lnk_nas", Name: "NAS"}}}
	srv := testServer(t, Options{Network: func() (mesh.Directory, error) { return dir, nil }})
	for _, c := range []struct {
		grants []mesh.Grant
		marked bool
		want   bool
	}{{ended, false, true}, {ended[:mesh.GrantListCap-1], false, false}, {nil, true, true}} {
		dir.Grants, dir.GrantsIncomplete = c.grants, c.marked
		w := do(t, srv, "GET", "/panel/api/network", testToken, "", "")
		var got Network
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%d grants: %d %s", len(c.grants), w.Code, w.Body)
		}
		if got.GrantsIncomplete != c.want || len(got.Machines) != 1 || len(got.Machines[0].Grants) != 0 || got.Machines[0].GrantsIncomplete != c.want {
			t.Fatalf("%d grants (marked %v): want incomplete %v, got %s", len(c.grants), c.marked, c.want, w.Body)
		}
	}
}

type uncheckedClipboard struct{}

func (uncheckedClipboard) Error() string   { return "Link cannot read this computer's clipboard" }
func (uncheckedClipboard) Unchecked() bool { return true }

// When Link cannot look at this clipboard at all, landed says "checked": false (so the window saves the text as a
// file), not a 409 that leaves the item waiting forever, and never "landed": true.
func TestClipboardWriteLinkCannotCheckIsUnchecked(t *testing.T) {
	srv := testServer(t, Options{
		SendClipboardLanded: func(id, text string) (bool, error) { return false, fmt.Errorf("checking: %w", uncheckedClipboard{}) },
	})
	w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_one/landed", testToken, "", `{"text":"hello"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"checked":false`) || !strings.Contains(w.Body.String(), `"landed":false`) {
		t.Fatalf("a write Link cannot check: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/send/clipboard-hold/clh_one/landed", "", "", `{"text":"hello"}`); w.Code != http.StatusForbidden {
		t.Fatalf("without the token: %d", w.Code)
	}
}

// A role's note is small text: it must reach WCAG AA (4.5:1) on the role's own background, in the dark and the light
// scheme alike (the light --muted on --surface-2 was 4.21:1).
func TestRoleNoteContrast(t *testing.T) {
	raw, err := fs.ReadFile(Assets(), "ui/panel.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(raw)
	rule := func(sel, prop string) string {
		m := regexp.MustCompile(regexp.QuoteMeta(sel) + `\s*\{[^}]*?` + prop + `:\s*var\((--[a-z0-9-]+)\)`).FindStringSubmatch(css)
		if m == nil {
			t.Fatalf("no %s in %q", prop, sel)
		}
		return m[1]
	}
	fg, bg := rule(".lk-roles small", "color"), rule(".lk-roles li", "background")
	light := css[strings.Index(css, "@media (prefers-color-scheme: light)"):]
	for name, block := range map[string]string{"dark": css[:strings.Index(css, "@media")], "light": light[:strings.Index(light, "\n}")]} {
		token := func(v string) string {
			m := regexp.MustCompile(regexp.QuoteMeta(v) + `:\s*(#[0-9a-fA-F]{6})`).FindStringSubmatch(block)
			if m == nil {
				t.Fatalf("%s: no %s", name, v)
			}
			return m[1]
		}
		if r := contrast(token(fg), token(bg)); r < 4.5 {
			t.Errorf("%s: the role note (%s %s on %s %s) is %.2f:1, want at least 4.5:1", name, fg, token(fg), bg, token(bg), r)
		}
	}
}

// contrast is the WCAG 2 contrast ratio of two #rrggbb colours.
func contrast(a, b string) float64 {
	lum := func(hex string) float64 {
		var c [3]float64
		for i := range c {
			v, _ := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
			x := float64(v) / 255
			if x <= 0.04045 {
				c[i] = x / 12.92
			} else {
				c[i] = math.Pow((x+0.055)/1.055, 2.4)
			}
		}
		return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
	}
	la, lb := lum(a), lum(b)
	return (math.Max(la, lb) + 0.05) / (math.Min(la, lb) + 0.05)
}

func TestPanelPageViewHook(t *testing.T) {
	type view struct {
		method, path string
		status       int
		bytes        int64
		duration     time.Duration
	}
	var views []view
	srv := testServer(t, Options{State: func() State { return State{} }, OnPageView: func(method, path string, status int, bytes int64, duration time.Duration) {
		views = append(views, view{method, path, status, bytes, duration})
	}})
	w := do(t, srv, http.MethodGet, "/panel/", "", "", "")
	if w.Code != http.StatusOK || len(views) != 1 {
		t.Fatalf("GET /panel/ code %d views %+v", w.Code, views)
	}
	if views[0].method != http.MethodGet || views[0].path != "/panel" || views[0].status != http.StatusOK || views[0].bytes != int64(w.Body.Len()) || views[0].duration < 0 {
		t.Fatalf("view %+v", views[0])
	}
	do(t, srv, http.MethodHead, "/panel/", "", "", "")
	do(t, srv, http.MethodGet, "/panel/panel.css", "", "", "")
	do(t, srv, http.MethodGet, "/panel/panel.js", "", "", "")
	do(t, srv, http.MethodGet, "/panel/api/state", testToken, "", "")
	do(t, srv, http.MethodGet, "/panel/nope", "", "", "")
	if len(views) != 1 {
		t.Fatalf("non-page requests counted as page views: %+v", views)
	}
}

func TestPairingWordsFirstRunOnly(t *testing.T) {
	first := true
	var calls int
	srv := testServer(t, Options{
		State: func() State { return State{Machine: &Machine{ID: "fixture"}, FirstRun: first} },
		PairingWords: func(_ context.Context, id string) (pairwords.Notice, error) {
			calls++
			if id != "fixture" {
				t.Fatalf("wrong machine: %s", id)
			}
			return pairwords.Notice{Text: "Example", Links: []pairwords.Link{{Text: "Example", Href: "https://openvibe.link/machines"}}}, nil
		},
	})
	get := func() *httptest.ResponseRecorder {
		return do(t, srv, "GET", "/panel/api/pairing-words", testToken, srv.Origin(), "")
	}
	w := get()
	var n pairwords.Notice
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &n) != nil || n.Text != "Example" || len(n.Links) != 1 {
		t.Fatal("missing notice")
	}
	first = false
	if get().Code != 204 || calls != 1 {
		t.Fatal("first-run notice fetched after dismissal")
	}
}

func TestALendIsMadeAndEndedOnlyThroughThisWindow(t *testing.T) {
	dir := t.TempDir()
	srv := testServer(t, Options{
		Lends:   func() ([]restream.Lend, error) { return restream.LoadLends(dir) },
		Lend:    func(l restream.Lend) error { return restream.SaveLend(dir, l, time.Now()) },
		EndLend: func(to string) error { return restream.EndLend(dir, to) },
	})
	body := `{"to":"@Sam","places":3,"upload_kbps":6000,"hours":"18:00-23:00"}`
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/lends", "", "", body); w.Code != http.StatusForbidden {
		t.Fatalf("no token, no lend: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/lends", testToken, "https://openvibe.link", body); w.Code != http.StatusForbidden {
		t.Fatalf("a page of the web cannot lend this machine: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/lends", testToken, "", `{"to":"sam","places":0}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "lend 1 to 100 places") {
		t.Fatalf("the lender is told what is wrong: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/lends", testToken, srv.Origin(), body); w.Code != http.StatusOK {
		t.Fatalf("lend: %d %s", w.Code, w.Body)
	}
	w := do(t, srv, http.MethodGet, "/panel/api/restream/lends", testToken, "", "")
	var got struct {
		Lends []struct {
			To     string `json:"to"`
			Places int    `json:"places"`
			Upload int    `json:"upload_kbps"`
			Hours  string `json:"hours"`
			Why    string `json:"why"`
		} `json:"lends"`
	}
	if json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Lends) != 1 || got.Lends[0].To != "sam" || got.Lends[0].Places != 3 ||
		got.Lends[0].Upload != 6000 || got.Lends[0].Hours != "18:00-23:00" {
		t.Fatalf("the window lists the lend: %s", w.Body)
	}
	if w := do(t, srv, http.MethodDelete, "/panel/api/restream/lends/sam", testToken, "", ""); w.Code != http.StatusNoContent {
		t.Fatalf("End now: %d %s", w.Code, w.Body)
	}
	if lends, _ := restream.LoadLends(dir); len(lends) != 0 {
		t.Fatalf("ended: %+v", lends)
	}
	if w := do(t, srv, http.MethodDelete, "/panel/api/restream/lends/sam", testToken, "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("nothing left to end: %d", w.Code)
	}
}

// The upload test runs only when the window asks for it with the token; reading the state never starts it. The
// address switch takes a plain true or false.
func TestRestreamUploadTestRunsOnlyWhenAskedAndTheSwitchStartsOff(t *testing.T) {
	tests, allow := 0, []bool{}
	srv := testServer(t, Options{
		State: func() State { return State{Restream: &Restream{QualityKbps: 6000}} },
		RestreamUploadTest: func(context.Context) (restream.Upload, error) {
			tests++
			if tests > 1 {
				return restream.Upload{}, errors.New("an upload test is already running")
			}
			return restream.Upload{Kbps: 24000}, nil
		},
		SetRestreamAllowPrivate: func(on bool) error { allow = append(allow, on); return nil },
	})
	for range 3 {
		w := do(t, srv, http.MethodGet, "/panel/api/state", testToken, "", "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"allow_private":false`) {
			t.Fatalf("state: %d %s", w.Code, w.Body)
		}
	}
	if w := do(t, srv, http.MethodGet, "/panel/api/restream/upload-test", testToken, "", ""); w.Code != http.StatusNotFound || tests != 0 {
		t.Fatalf("a GET never tests: %d, %d tests", w.Code, tests)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/upload-test", "", "", ""); w.Code != http.StatusForbidden || tests != 0 {
		t.Fatalf("no token: %d, %d tests", w.Code, tests)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/upload-test", testToken, "", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"kbps":24000`) {
		t.Fatalf("test: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/upload-test", testToken, "", ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already running") {
		t.Fatalf("a second test: %d %s", w.Code, w.Body)
	}
	for _, body := range []string{``, `{}`, `{"on":"yes"}`, `{"on":true,"host":"10.0.0.1"}`} {
		if w := do(t, srv, http.MethodPost, "/panel/api/restream/allow-private", testToken, "", body); w.Code != http.StatusBadRequest {
			t.Fatalf("%q: %d", body, w.Code)
		}
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/allow-private", testToken, "http://evil.example", `{"on":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("another origin: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/allow-private", testToken, "", `{"on":true}`); w.Code != http.StatusOK || !reflect.DeepEqual(allow, []bool{true}) {
		t.Fatalf("switch: %d %v", w.Code, allow)
	}
}

// "Send my streams from this machine" starts off, and only this window with its token and its own origin sets it.
func TestRestreamSendSwitchStartsOffAndOnlyThisWindowSetsIt(t *testing.T) {
	var sends []bool
	srv := testServer(t, Options{
		State:           func() State { return State{Restream: &Restream{QualityKbps: 6000}} },
		SetRestreamSend: func(on bool) error { sends = append(sends, on); return nil },
	})
	if w := do(t, srv, http.MethodGet, "/panel/api/state", testToken, "", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"send":false`) {
		t.Fatalf("state: %d %s", w.Code, w.Body)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/send", "", "", `{"on":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("no token: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/send", testToken, "http://evil.example", `{"on":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("another origin: %d", w.Code)
	}
	if w := do(t, srv, http.MethodPost, "/panel/api/restream/send", testToken, "", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("no on: %d", w.Code)
	}
	for _, on := range []string{"true", "false"} {
		if w := do(t, srv, http.MethodPost, "/panel/api/restream/send", testToken, "", `{"on":`+on+`}`); w.Code != http.StatusOK {
			t.Fatalf("on %s: %d", on, w.Code)
		}
	}
	if !reflect.DeepEqual(sends, []bool{true, false}) {
		t.Fatalf("the switch was set %v, want on then off", sends)
	}
}
