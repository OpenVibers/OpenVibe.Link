//go:build !linux && !windows

package restream

import (
	"context"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// ownsPeer on macOS and the BSDs: lsof (part of macOS) lists the sockets process pid holds. Without lsof nothing is
// owned, and the place is not sent to.
func ownsPeer(pid int, network string, from, to netip.AddrPort) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lsof := "/usr/sbin/lsof" // a service's PATH may not have /usr/sbin
	if _, err := os.Stat(lsof); err != nil {
		lsof = "lsof"
	}
	out, err := exec.CommandContext(ctx, lsof, "-nP", "-a", "-p", strconv.Itoa(pid), "-i", strings.ToUpper(network), "-F", "n").Output()
	return err == nil && lsofOwns(string(out), network == "udp", from, to)
}
