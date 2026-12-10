//go:build linux

package agent

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
)

// asJobsUser runs the fleet probe as the jobs' user (worker.run_as) when this Link runs as root: the probe reads the
// owner's sandbox, which is that user's, and a folder the runner makes there stays that user's (plan 8.9). Nil when
// there is no such user or this Link is not root (it then probes as itself, as before).
func asJobsUser(r *config.RunAs) func(*exec.Cmd) {
	if r == nil || os.Geteuid() != 0 {
		return nil
	}
	uid, gid := r.UID, r.GID
	return func(cmd *exec.Cmd) {
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: uid, Gid: gid}
	}
}
