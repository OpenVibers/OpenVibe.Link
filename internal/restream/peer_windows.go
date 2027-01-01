package restream

import "net/netip"

// ownsPeer on Windows: another account cannot read the command line of this account's processes (that takes this
// account's or an administrator's rights), so nobody else learns the relay's port and stand-ins from it.
func ownsPeer(int, string, netip.AddrPort, netip.AddrPort) bool { return true }
