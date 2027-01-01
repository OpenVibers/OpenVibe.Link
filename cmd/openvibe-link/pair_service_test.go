package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/fakebot"
	"github.com/OpenVibers/OpenVibe.Link/internal/service"
)

// OPENVIBE_LINK_HOME picks another home just as --home does: the machine's service may be another Link's, so it is
// left alone, and nothing says it was restarted.
func TestPairWithTheHomeFromTheEnvironmentLeavesTheServiceAlone(t *testing.T) {
	srv := fakebot.New()
	defer srv.Close()
	srv.AddCode("WXYZ2345")
	t.Setenv(config.EnvHome, shortHome(t))
	t.Setenv("PYTHONPATH", pythonPath(t))
	var controls []string
	oldStatus, oldControl := serviceStatus, serviceControl
	serviceStatus = func(service.Options) string { return "running" }
	serviceControl = func(_ service.Options, action string) error { controls = append(controls, action); return nil }
	defer func() { serviceStatus, serviceControl = oldStatus, oldControl }()
	out, errOut, code := cli(t, "pair", "--code", "wxyz-2345", "--robot", fakebot.RobotID, "--server", srv.URL())
	if code != 0 {
		t.Fatalf("pair failed: %s", errOut)
	}
	if len(controls) != 0 || strings.Contains(out, "has been restarted") || !strings.Contains(out, "left alone") {
		t.Fatalf("another Link's service was restarted or said to be: %v %s", controls, out)
	}
}

// The default home's pairing says "restarted" only when the restart worked.
func TestPairSaysRestartedOnlyWhenTheServiceWasRestarted(t *testing.T) {
	t.Setenv(config.EnvHome, "")
	g := &globals{paths: config.HomePaths(t.TempDir())}
	oldStatus, oldControl := serviceStatus, serviceControl
	defer func() { serviceStatus, serviceControl = oldStatus, oldControl }()
	serviceStatus = func(service.Options) string { return "running" }
	for _, c := range []struct {
		err  error
		want string
	}{{nil, "has been restarted with the new credential"}, {errors.New("access denied"), "could not be restarted (access denied)"}} {
		serviceControl = func(service.Options, string) error { return c.err }
		var out bytes.Buffer
		if err := finishPair(g, pairArgs{}, &config.Config{}, false, &out); err != nil || !strings.Contains(out.String(), c.want) {
			t.Fatalf("restart error %v: %v %q", c.err, err, out.String())
		}
		if c.err != nil && strings.Contains(out.String(), "has been restarted") {
			t.Fatalf("a restart that failed is said to have worked: %q", out.String())
		}
	}
}
