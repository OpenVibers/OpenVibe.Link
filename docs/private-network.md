# A private network on your own domain (exploration)

Plan item 167 asks us to explore a simple hosted private network: your machines and agents reach each other by name on
a domain you own, and only the connections you approve exist. This page is that exploration. **It is an idea, not a
product.** OpenVibe runs no private network, publishes no names and makes no tunnels for it. Nothing here changes a
connection or acts on anyone else's device.

## Where it lives

OpenVibe.Link. The plan first placed it under Events, but Events delivers durable events, and this is about machines
reaching each other. Link is already on each of your machines and already holds what such a network needs:

- one sign-in per machine (its node principal from pairing), with no open ports;
- approved access between your machines: Network's signed, scoped, revocable grants (`openvibe-link access`,
  [access-and-agents.md](access-and-agents.md)), checked again on the target for every use;
- the machine's addresses on its own networks (`specs`, sent with check-in so Computer can find it);
- Connect for putting one port on the web behind sign-in ([connect.md](connect.md)). That is the public case; a
  private network is the case where nothing is public at all.

Network would keep the account side: proof that you hold the domain, the list of machines on it, and the grants. Link
would never become the authority for any of them.

## What you can try today

```sh
openvibe-link mesh preview --domain home.your-name.net            # this machine's name: its hostname
openvibe-link mesh preview --domain home.your-name.net --name nas --json
```

It prints the name this machine would have (`nas.home.your-name.net`), the addresses on its own networks, and the TXT
record name that would show the domain is yours (`_openvibe.home.your-name.net`). When OpenVibe Link is running and
paired through Network, it also lists your other paired machines, each with the name it would get, and says which of
today's access grants would connect it to this machine and in which direction ("this machine may: send it files",
"NAS may: watch its screen"), or that none would. Revoked and expired grants, grants with no scope or one Link does not
know (the grant verifier refuses those), and grants between two other machines are left out; a name two machines would share is flagged. Network lists only machines with a Link Send key, so a
current grant with a machine it left out (or another person's) is shown under that machine's id rather than dropped,
and an answer from Network without the lists is reported as missing, never as "none". Network lists only the 100
newest grants with this machine, revoked ones included, so when its list is that long the preview says an older current
grant may be missing (`grants_incomplete` in `--json`, on the preview and on each machine) instead of "no current
grant". A Link that is running but does not answer in time (Network slow) is told apart from one that is not running. It reads the hostname and the machine's own network addresses,
and asks the running Link (over its local socket) for the list, which the Link reads from Network: id, name and online
for each machine and the grants without their tokens. It writes nothing, here or on Network. Without a running, paired
Link the rest still prints and the list says why it is missing.

Link's window (`openvibe-link panel`, loopback only) shows the same list as a read-only **Your private network**
section: each of your other machines, whether Network last saw it online, and each current grant with this machine in
plain words ("This computer may use it: send files", "It may use this computer: watch the screen · 1 h 59 min left"),
or "Not connected to this computer". When Network's grant list was cut off (`grants_incomplete`) it says so under the
list and never shows a machine as not connected: one without a listed grant reads "No current grant among those Network
listed; an older one may still connect it". It has no proposed names (the window has no domain) and no buttons. It reads the
same two lists through the same code as the preview (`GET /panel/api/network`), every 30 seconds while the window is
visible. A failed read clears the list and says why, and a grant whose end passes between reads drops out.

**Everything it prints is unverified**, and it says so on each line (and under `status` in `--json`): the domain's
ownership (no TXT record is looked up), the names (proposed, not registered or answered anywhere), the addresses (read
here, never tried from another machine), approval (no machine or agent is approved for the network; an access grant is
not that approval) and reachability (no connection is tried, and "online" is only Network's last report). Passing the domain check means someone could own the name, not that you do.

It refuses a domain no one can own: a bare ending (`net`), a public suffix (`co.uk`, `github.io`), an ending that is
not an ICANN top-level domain on the public suffix list this build carries, an address, `.local`, `.lan`, `.home`,
`.internal`, `.arpa`, `.test` and the other special endings, `example.com`, and OpenVibe's own domains. A name with
other letters must be written in its `xn--` form, and that form must be the real encoding of a valid name; a label with
hyphens in its third and fourth places is refused unless it is one.

## The shape it would take

1. **Your domain.** You name a domain or subdomain you hold. Network gives you a one-time value to put in a TXT record
   at `_openvibe.<domain>`, and checks it before anything uses the name. Losing the record ends the network's names.
2. **Your machines.** Each paired machine you add gets one name, `<machine>.<domain>`. Names are answered only inside
   the network, by Link on each machine, never by public DNS.
3. **Approved connections only.** No machine reaches another by default. You approve each pair (or each agent) with a
   grant, the same kind `openvibe-link access` makes, and a revoked or expired grant cuts the path within seconds.
   Your own level on the target machine still wins.
4. **No open ports.** Machines on the same network try a direct path first; otherwise traffic goes through OpenVibe's
   relay, encrypted end to end between the two machines. A machine that cannot reach Network fails closed.
5. **Agents.** An agent gets a name and grants of its own, so you can give it one machine and one port without giving
   it your whole network.

## Questions still open

- The tunnel: WireGuard keys held by Link, or the existing relay only. Either needs its own security review.
- Whether a network may hold another person's machines. For now only your own; anything more needs their approval on
  their machine, never yours.
- Price and limits, if any. Nothing here may charge or meter.
- Phones: the Android app has no VPN service and would need one, with the owner's decision first.

## Not in scope

No inbound listener, no shared key, no change to a router or another person's device, and no DNS record made for you.
A network role never turns this on; the local configuration stays the upper bound.
