//go:build !linux

package agent

import (
	"os/exec"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
)

// asJobsUser: only Linux runs jobs as another user and keeps people's sandboxes; elsewhere the probe runs as this Link.
func asJobsUser(_ *config.RunAs) func(*exec.Cmd) { return nil }
