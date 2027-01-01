# Link's window (the quick panel and the full window)

Designed 2026-11-07 (domains plan §13.1). `index.html`, `panel.css` and `panel.js` are the whole UI: no build, no
framework, no network fetches beyond the daemon itself. Narrow (the tray's popover, a phone) it stacks; from 720 px it
is two columns and adds your devices and the activity log beside the controls.

## What the daemon serves

The daemon serves this folder at `http://127.0.0.1:<port>/panel/` and opens it with a per-session token in the
fragment: `/panel/#t=<token>`. The page sends that token as `X-Link-Panel` on every request. The daemon refuses:
- anything without the token;
- any request whose `Origin` is not its own loopback origin;
- any bind other than loopback.

| Call | Body | What it does |
|---|---|---|
| `GET /panel/api/pairing-words` | — | First run only: Network's public explanation and settings links for this machine, independent of the state poll. |
| `GET /panel/api/state` | — | Everything the window shows (below). Polled every 3 s while the window is visible. |
| `POST /panel/api/pause` | `{ "paused": true }` | The local kill switch: it stops everything at once and always wins over any remote request. |
| `POST /panel/api/running/:id/stop` | — | Stops one running thing. |
| `POST /panel/api/codes/tasks/:id/stop` | — | Stops the local Codes task the window lists. A task that is not running on this computer is refused (`409`). |
| `POST /panel/api/capabilities/:id` | `{ "on": false }` | Turns a capability on or off. Turning one on is the consent step. |
| `POST /panel/api/shares` | `{ "port": 3000 }` | Shares a local port through Connect, behind the person's sign-in. |
| `DELETE /panel/api/shares/:port` | — | Ends that share. |
| `GET /panel/api/network` | — | Read-only "Your private network": `{ "machines": [{ "id", "name", "online", "not_listed", "grants": [{ "id", "direction": "out"\|"in", "scopes", "expires_at" }], "grants_incomplete" }], "grants_incomplete" }`, only current grants with this machine; `grants_incomplete` means Network's list reached its 100-grant cap, so a machine without a listed grant is never shown as not connected. Read every 30 s while visible; `503 { "error" }` when Network's lists could not be read, shown as that, never as "none". |
| `GET /panel/api/restream/lends` | — | "Lend this machine" ([docs/restream.md](../../../docs/restream.md)): `{ "lends": [{ "to", "places", "upload_kbps", "hours", "until", "since", "open", "why" }] }`. `open` says whether the lend carries anything now; `why` says why not. Read every 30 s while visible. |
| `POST /panel/api/restream/lends` | `{ "to": "sam", "places": 3, "upload_kbps": 6000, "hours": "18:00-23:00", "until": "2027-02-01T00:00:00Z" }` | The lender's yes, kept on this machine only (`<config>/restream-lends.json`, 0600). It takes the place of an earlier lend to the same person. `upload_kbps` 0 and `hours` "" mean no limit of its own and any hour; `until` may be left out. `400 { "error" }` says what is wrong. |
| `DELETE /panel/api/restream/lends/:to` | — | End now: that person's places stop here within one report and go back to OpenVibe. |
| `GET /panel/api/send/targets` | — | The person's other paired machines with receive keys. |
| `GET /panel/api/send/inbox` | — | Pending encrypted items, shown with Accept and Decline. |
| `GET /panel/api/send/key` | — | This machine's Locker private key, returned only to the token-protected loopback window. |
| `POST /panel/api/files` | `{ "target_node": "lnk_…", "envelope": "base64" }` | Relays Locker ciphertext to one of the person's other machines. |
| `POST /panel/api/files/:id/accept` | — | Returns ciphertext for local Locker opening after the person chooses Accept. |
| `POST /panel/api/files/:id/decline` | — | Removes the incoming item. |
| `POST /panel/api/files/:id/complete` | — | Removes the accepted item after download starts. |
| `POST /panel/api/first-run` | `{ "uses": ["codes", "browser"], "skip": false }` | The first-run answer. Uses are `codes`, `browser`, `models`, `earn` and `vibe`. The daemon turns on what each says (`earn` stays off until it is confirmed on Exchange) and stops asking; `skip: true` only stops asking. |
| `POST /panel/api/clipboard` | `{ "on": true }` | The per-machine clipboard-sharing switch, off by default; text only. The daemon seals each new clipboard change for the person's other machines while the window is closed. |
| `POST /panel/api/restream/upload-test` | — | The person's upload test, only on the button: random bytes to OpenVibe for about 8 s, then `{ "kbps", "at" }`, kept for "about N places". Refused (`409`) while Link is paused, while a restream sends to a place, or while a test runs (`openvibe-link restream test` is the same test from the terminal). |
| `POST /panel/api/restream/send` | `{ "on": true }` | "Send my streams from this machine": Link's service runs the own worker while it is on (docs/restream.md), and hands every place back before it stops. Off by default; only this window or `openvibe-link restream on\|off` on this machine sets it. |
| `POST /panel/api/restream/allow-private` | `{ "on": true }` | "Allow places inside my network" for restream places (private, loopback, link-local). Off by default; only this window sets it, and the window asks first. |
| `POST /panel/api/send/auto-accept` | `{ "on": true }` | Save incoming items from the person's own machines without asking, per machine. Off by default; the daemon saves files to Downloads and clipboard text to the clipboard while the window is closed. |

## `GET /panel/api/state`

Every key is optional. A section with nothing in it is left out; the window never shows sample data.

```json
{
  "machine": { "id": "dev_01M6Q1Z8V4T7R2N5K3B9C6D0EF", "name": "Workshop desktop", "os": "linux", "online": true, "paused": false, "needs_you": 1 },
  "running": [{ "id": "r_1", "kind": "agent", "title": "Vibe is comparing three hosting plans", "detail": "Browser", "started_at": "2026-11-07T10:02:00Z" }],
  "capabilities": [{ "id": "browser", "name": "A browser for your agents", "who": "Your agents, after you approve each task", "on": true }],
  "roles": [{ "id": "codes.worker", "name": "Runs your coding jobs", "state": "on", "on": true, "note": "On here" }],
  "shares": [{ "port": 3000, "url": "https://dev--alex.openvibe.website", "expires_at": "2026-11-07T22:00:00Z" }],
  "devices": [{ "name": "Workshop desktop", "kind": "desktop", "online": true, "here": true }],
  "gpu": { "name": "RTX 3090", "vram_gb": 24, "models": [{ "name": "Qwen2.5 14B", "tps": 41, "loaded": true }] },
  "earnings_today": { "coins": 120 },
  "codes": {
    "agents": [{ "id": "claude-code", "name": "Claude Code", "state": "ready", "version": "2.1.3" }, { "id": "codex", "name": "Codex", "state": "signin", "hint": "codex login" }],
    "tasks": [{ "id": "tsk_01M6Q1Z8V4T7R2N5K3B9C6D0EF", "title": "Make every page work at 320 px", "folder": "~/code/openvibe-site", "agent": "Claude Code", "state": "running", "started_at": "2026-11-07T09:52:00Z", "url": "https://openvibe.codes/tasks/tsk_01M6Q1Z8V4T7R2N5K3B9C6D0EF" }]
  },
  "activity": [{ "at": "2026-11-07T10:02:00Z", "text": "Vibe opened a browser to compare hosting plans" },
    { "at": "2026-11-07T09:52:00Z", "text": "Job handed over by you · to Workshop desktop · Claude Code, model opus · accepted", "watch": "https://openvibe.codes/tasks/tsk_01M6Q1Z8V4T7R2N5K3B9C6D0EF", "stop": "receipt:3" }],
  "clipboard": false,
  "auto_accept": false
}
```

- `machine.id` is the machine's own id after pairing, so "New task on this computer" can preselect it.
- `running[].kind` is `agent`, `desk`, `share` or `model`.
- `running[].action`, when present, names the row's button instead of Stop: `take` (Take over) or `give` (Give back).
  The button posts to the same `running/:id/stop`.
- `codes.agents[].state` is `ready`, `signin` (then `hint` is the CLI's own sign-in command) or `missing`
  (then `install` is the command that installs it, when Link knows one). The window shows the command to copy.
- `codes.tasks[]` are the Codes jobs this worker ran today: `state` is `running`, `waiting`, `done`, `failed` or
  `stopped`; `folder` shows the home directory as `~`; `url` is only ever `https://openvibe.codes/tasks/<id>`.
- `roles[]` are the roles the owner picked for this machine on OpenVibe.Network. `state` is one of `assigned` (nothing
  for it is set up here), `configured` (set up, not verified ready now), `on` (set up and ready now), `off` (off in
  this computer's settings, paused, or stopped from Bot) or `unknown` (a role this Link does not know, or `last_known:
  true` when the link to the hub is down); `on` is `state == "on"`, and `note` says why in plain words. The window
  writes the state in words, draws only the newest answer, and shows the last roles as unknown while Link is not
  answering. It only shows them, with a link to change them on the hub.
- `restream` is the "Restream" section (docs/restream.md). `ffmpeg` is the one it uses, or `install` the one
  command for this system when there is none. `source` (`openvibe` or `here`), `keys` (`sealed`: "Sealed for this
  run", only in memory; `here`: "Kept only on this machine", in Link's store), `places[]` (each `place`, `state`:
  `starting`, `live`, `retrying`, `waiting` (for a limit, with `waits` saying why), `failed`, `refused` or `stopped`,
  `attempts`, `last_error`, `next_try`) and
  `upload_in_use_kbps` are there only while a restream sends. `upload_kbps`, `tested_at` and `fits` ("about N places
  at `quality_kbps`") come only from the person's own test; `warning` is set when more places are on than fit.
  `send` is the "Send my streams from this machine" switch. `now` is set while it is on and nothing sends: what Link's
  service waits for and the one thing to do, in the words `openvibe-link restream status` uses. The line under the
  switch shows it (or "On. It is starting."), or "Off. Turn it on with the switch above.", and hides while sending.
- `machine.needs_you` counts what waits for the person: it puts a dot on the ring.
- `first_run: true` shows the "What's this computer for?" question at the top, until it is answered or skipped.
- The ring shows:
  - green when online;
  - blue and filling while things run;
  - a slash when paused;
  - grey while not connected.

`testdata/state.json` is a full example. The preview and the tests serve it as the answer.
