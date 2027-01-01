package restream

import (
	"net/netip"
	"os"
	"strconv"
)

// ownsPeer: does process pid hold the socket at from? Its /proc/<pid>/fd names every socket it holds; /proc/net says
// which socket is at from. Every socket that could be at from must be its own.
func ownsPeer(pid int, network string, from, to netip.AddrPort) bool {
	udp := network == "udp"
	var inodes []string
	for _, name := range map[bool][]string{false: {"tcp", "tcp6"}, true: {"udp", "udp6"}}[udp] {
		if b, err := os.ReadFile("/proc/net/" + name); err == nil {
			inodes = append(inodes, procSockets(string(b), udp, from, to)...)
		}
	}
	if len(inodes) == 0 {
		return false
	}
	dir := "/proc/" + strconv.Itoa(pid) + "/fd/"
	fds, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	held := map[string]bool{}
	for _, fd := range fds {
		if l, err := os.Readlink(dir + fd.Name()); err == nil {
			held[l] = true
		}
	}
	for _, in := range inodes {
		if !held["socket:["+in+"]"] {
			return false
		}
	}
	return true
}
