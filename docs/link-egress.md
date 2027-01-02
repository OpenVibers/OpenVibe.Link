# Browsing through your own Link

Link automatically offers an authenticated browsing endpoint for its owner's cloud sessions after pairing.
The switch, offline choice, monthly limit (20 GB by default) and site exceptions are on openvibe.link.
Only public web destinations on TCP ports 80 and 443 are allowed. DNS is resolved and pinned on the Link device;
private, local, metadata and IPv6 translation addresses are refused.

Connect carries a WebSocket byte stream through its existing share relay. The stream contains HTTP CONNECT,
ordinary HTTP proxy requests, or authenticated SOCKS5 CONNECT. Both Connect and Link ask Network about every
new stream. Network compares the current device owner with the Run session owner, checks the credential hash,
expiry, opt-out and cap. A cookie or an ordinary share API key never grants access to the browsing endpoint.
Link checks active streams again every five seconds, closing them on expiry, revocation, opt-out or a reported
battery/metered state. OS readings are best effort: Linux battery/NetworkManager, macOS battery, Windows battery/network cost.

The shared desk plugin adds only the desk name to `desk-sandbox`. The Link authenticates to Network, reads the
session assigned to its own machine, and gets a fresh credential kept in its proxy process. Chrome never receives
that credential. Its namespace reaches one gateway proxy socket only; all direct forwarding is refused. Chrome
also disables direct DNS, QUIC and non-proxied WebRTC UDP, with the loopback bypass disabled.

A lent desktop that is a cloud desk runs the same way (`--link-egress-desk <desk> --link-egress-app browser`, and no
`--egress public`): the bridge's flags go to its browser app, and no program in it reaches anything but that bridge.

A browser a desk host keeps warm for cloud desks runs the same way with `--link-egress-late` instead of a desk name:
its bridge is in place and refuses everything, dialing neither the relay nor a site, until the plugin names the one
cloud desk that took it on the sandbox's stdin. The Link then reads that desk's plan as above and binds it, once
(a second bind is refused); it answers `bound`, or `refused` and ends the browser. Bytes are counted against that
session from the first one, and nothing of the browser went out before.

A running desk reads its plan again every five seconds only while that cannot cut a connection: when the plan routes
nothing through a computer, or when Network marks it `stable_credentials` (a re-read hands back the same session and
credential, Network#1572). Network today issues a new credential on every read, so a plan with a link path is kept
for the desk's life; the exit still re-checks each of its streams with Network every five seconds, and a site rule
that names "home" exits at the owner's machine that Network approved for the stream.

The device persists bandwidth reservations before forwarding bytes, shared across its sessions and directions.
Reservations may overcount after a failed write or crash; restarting Link does not reopen the monthly allowance.
The allowance is per Link device. A damaged usage file refuses service until repaired by the owner.
The same usage file also counts today (UTC) and what restreaming sends ([restream.md](restream.md), "Limits"):
a machine's traffic is counted once, so what a stream sends counts toward the month's browsing allowance too.
Every part of a running Link that opens the usage file gets the same count. A usage file written before the day
was counted takes this month's use as today's, on that day only: it can overcount, never undercount.

## Did a page really come through this computer?

An online machine, a checked switch and the installed release do not prove it. `openvibe-link status` on the owner's
computer has a `Browsing:` line (and `browsing` in `status --json`) with what its exit did since Link started:
`ready` when OpenVibe's relay reaches it and OpenVibe's network took its address (or `not ready` and why), how many
connections a site answered through it and when the last one was, and how many were refused, with the last reason
(OpenVibe did not confirm the session; paused on battery or a metered connection; the month's limit is used; the
site is not allowed or did not answer). A connection counts as carried once the site's first bytes come back through
it, before they reach the desk. If a cloud desk loads a page while the count stays the same, the page came another
way: OpenVibe's address (the offline choice) or a site exception. The line names no session, credential or site, and
the counts start again when Link restarts. A shared desk host says `off`.

Run must renew authorization within two minutes and revoke it when ending the desk. A missing or unavailable
Network never means direct fallback. The saved offline choice applies when the Link connection cannot be made:
use OpenVibe's address or wait. Explicit site exceptions use OpenVibe's address and public-only DNS there.

Deployment order: Network's expand migration and routes, Connect's expand migration and route, Link including
the updated computer plugin on cloud desk hosts and home devices, then Run. Existing cloud hosts must be upgraded
before enabling Run's integration. The integration applies to browser desks created through Run; providers must
use that session path to inherit the policy. No blind-fill files are modified.

## Routes: other people's OpenVibe connections through this machine

A route (Network [docs/routes.md](https://github.com/OpenVibers/OpenVibe.Network/blob/main/docs/routes.md), plan routes
R4) can leave through a Link machine. The same exit carries it, with a **route credential** beside the session
credential: the caller opens the relay from Network's `POST /api/v1/routes/:name/open` answer (`relay_url`) with
`X-OV-Session`, `X-OV-Egress` and `X-OV-Route: <route name>`, then sends `CONNECT host:port` with
`Proxy-Authorization: Basic base64(session:credential)` (or SOCKS5 with the same user and password).

- **Every open is rechecked** with Network (`POST /api/v1/link-egress/open` with `route`), and every open connection
  again every five seconds. The answer must be this session on this machine, unexpired, for that route, with exactly
  one host name and one port. Any other host or port, an address in place of the name, a pattern, or a second port is
  refused on the machine before anything is dialed.
- **Public addresses only**, whatever a route says: the machine looks the name up once, refuses it unless every address
  is public (no private, local, metadata or translation address), and connects to the address it checked. A name that
  answers differently a moment later is never looked up again for that connection.
- **Two switches, both off by default.** `"routes": true` in this machine's `config.json`, and on a person's computer
  the switch on My machines (openvibe.link/machines): "Other people's OpenVibe connections go out through this
  computer's internet, so those sites see your address." With this machine's switch off Network is not even asked.
- **The month's allowance** is the owner's browsing limit, from Network's answer to this machine's heartbeat; the bytes
  count once in the same usage file (`routes` is their share of it). Until a heartbeat is answered nothing opens.
  Used up, switched off on either side, a revoked machine, a paused route or a changed host or port: open route
  connections end within five seconds.
- **OpenVibe's own machines** (and a project's) heartbeat as `routes_only`: they carry route connections and never a
  person's browsing. A shared desk host never offers its connection, for routes neither.
- The machine makes no connection of its own choosing for a route: no probe, no test dial. It dials the one host and
  port Network answered for that credential, when the caller asks, and nothing else.
- `openvibe-link status` has a `Routes:` line: off, or on with how many are open now and how much this month, and where
  to switch it off. It names no route, site or caller.

Connect's relay must pass `X-OV-Route` on to Network's open check; until it does, Connect refuses route streams.
