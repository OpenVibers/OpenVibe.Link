package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	linkegress "github.com/OpenVibers/OpenVibe.Link/internal/egress"
)

// desk-sandbox reads its own flags up to "--" (a browser's flags after it are never the Link's), shows its usage
// without a program, and refuses (125, never running the program unconfined) where desks cannot be sandboxed: here a
// config with no worker.run_as.
func TestDeskSandboxCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"desk-sandbox"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "usage: openvibe-link desk-sandbox") {
		t.Fatalf("no program: code %d, stderr %q", code, errb.String())
	}
	errb.Reset()
	// Never the test process's own fds 3 and 4: they are the Go runtime's poller here.
	in, out2, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer out2.Close()
	deskPipe = func() (*os.File, *os.File, error) { return in, out2, nil }
	defer func() { deskPipe = inheritedDeskPipe }()
	home := t.TempDir()
	code := run([]string{"desk-sandbox", "--home", home, "--memory-mb", "64", "--", "/bin/true", "--headless=new", "--home", "x"}, &out, &errb)
	if code != 125 || !strings.Contains(errb.String(), "desk-sandbox:") {
		t.Fatalf("unconfinable: code %d, stderr %q", code, errb.String())
	}
	if runtime.GOOS == "linux" && !strings.Contains(errb.String(), "worker.run_as") {
		t.Fatalf("the refusal should say what is missing: %q", errb.String())
	}
}

// --link-egress-app is a lent cloud desktop's: without the cloud desk it names nothing to bridge, and a warm browser
// has no apps, so both are refused with the usage before anything starts.
func TestDeskSandboxLinkEgressAppNeedsItsDesk(t *testing.T) {
	for _, args := range [][]string{
		{"desk-sandbox", "--link-egress-app", "browser", "--", "/bin/true"},
		{"desk-sandbox", "--link-egress-late", "--link-egress-app", "browser", "--", "/bin/true"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 2 || !strings.Contains(errb.String(), "--link-egress-app NAME") {
			t.Fatalf("%q: code %d, stderr %q", args, code, errb.String())
		}
	}
}

// A warm browser's desk-sandbox binds the one cloud desk named on its stdin, and nothing else: a name that is not a
// cloud desk, no name, a plan the Network does not give or a bridge already bound answer "refused" and end the desk.
func TestBindLateDeskBindsOneCloudDeskOrEndsIt(t *testing.T) {
	const cloud = "desk-s0123456789abcdef"
	for _, tc := range []struct {
		name, in string
		planErr  error
		bindErr  error
		want     string
	}{
		{"its lease", cloud + "\n", nil, nil, "bound\n"},
		{"not a cloud desk", "desk-a\n", nil, nil, "refused\n"},
		{"no name", "", nil, nil, "refused\n"},
		{"no plan", cloud + "\n", errors.New("browsing connection refused"), nil, "refused\n"},
		{"already bound", cloud + "\n", nil, errors.New("already bound"), "refused\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			var bound []linkegress.Plan
			var boundDesks []string
			ended := false
			var out bytes.Buffer
			bindLateDesk(context.Background(), strings.NewReader(tc.in), &out,
				func(_ context.Context, desk string) (linkegress.Plan, error) {
					asked = append(asked, desk)
					return linkegress.Plan{Mode: "link", Session: "s-" + desk}, tc.planErr
				},
				func(desk string, p linkegress.Plan) error {
					boundDesks, bound = append(boundDesks, desk), append(bound, p)
					return tc.bindErr
				},
				func() { ended = true })
			if out.String() != tc.want || ended != (tc.want != "bound\n") {
				t.Fatalf("answered %q, ended %v", out.String(), ended)
			}
			if tc.want == "bound\n" && (len(asked) != 1 || asked[0] != cloud || len(bound) != 1 || bound[0].Session != "s-"+cloud ||
				len(boundDesks) != 1 || boundDesks[0] != cloud) {
				t.Fatalf("asked %v, bound %v for %v", asked, bound, boundDesks)
			}
			if tc.name == "not a cloud desk" && len(asked) != 0 {
				t.Fatal("the Network was asked for a desk that is no cloud desk")
			}
		})
	}
}
