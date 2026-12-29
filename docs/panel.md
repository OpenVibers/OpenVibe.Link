# Link's own window

`openvibe-link` serves a small page on the machine itself: what runs here, what this computer allows, the shares it
keeps, and what happened. The design and the JSON it reads are in
[`internal/panel/ui/README.md`](../internal/panel/ui/README.md); this page is how it is served and what protects it.

## Opening it

- The tray's **Open Link** (the first item) opens it. The first time the tray runs, it opens by itself.
- `openvibe-link panel` prints its address for a terminal without a tray.

The address is `http://127.0.0.1:<port>/panel/#t=<token>`: the port is picked free at each start and the token is new
for every run (32 random bytes). The token is in the fragment, so the browser never sends it in a request or in a
`Referer`.

## What protects it

- **Loopback only.** It binds `127.0.0.1`; it never binds `0.0.0.0` or another interface. There is no TLS: the traffic
  does not leave the machine.
- **A token on every API call.** `/panel/api/*` needs `X-Link-Panel: <token>`; without it, or with another value, the
  answer is `403`. Static files (`/panel/`, `panel.css`, `panel.js`) need no token: they are public code.
- **Its own origin only.** When a request carries an `Origin`, it must be the panel's own loopback origin. A page on
  another site cannot call the API, even if it guesses the port.
- **No CORS.** The daemon writes no `Access-Control-*` header at all, so no other origin can read an answer.
- **No listing.** Only the three files are served; the folder's `README.md` and `testdata/` are not embedded in the
  binary and answer `404`.

A restart makes a new port and a new token: an old link stops working.

## The API

| Call | What it does | Today |
|---|---|---|
| `GET /panel/api/state` | Everything the page shows | Machine (with its paired id), running (waiting approvals, jobs, connected shares, desks), capabilities, roles, shares, Codes (the agent CLIs here and the worker's tasks today), activity |
| `GET /panel/api/network` | "Your private network": your other machines and the current grants between each and this one | Read-only: the same two Network reads as `mesh preview`, no write; `503` with the reason when the read fails or this machine is not paired through Network |
| `POST /panel/api/pause` `{ "paused": true }` | The local kill switch, the same latch as `openvibe-link stop` / the tray | Real |
| `POST /panel/api/running/:id/stop` | Stops one running thing | Waiting approvals (deny), jobs (cancel), shares (end); `409` for a malformed job id, a job the worker does not hold, one that already ended, or no worker; `browser:take` and `browser:give` take over the agent's browser and give it back ([computer.md](computer.md#taking-over-the-agents-browser-plan-item-22)) |
| `POST /panel/api/codes/tasks/:id/stop` | Stops a local Codes task | Real: cancels the Run job in the worker, the same way Codes' own stop does; `409` when it is not running here or its Run job already ended |
| `POST /panel/api/capabilities/:id` `{ "on": false }` | Turns a capability off here | Real; persisted in `<state>/panel.json` |
| `POST /panel/api/shares` `{ "port": 3000 }` | Shares a port through Connect | Real for a share Connect already picked for this computer |
| `DELETE /panel/api/shares/:port` | Ends that share | Real |
| `POST /panel/api/first-run` `{ "uses": ["codes", "browser"] }` | The first-run answer: records it in `<state>/panel.json`, turns on a browser (`browser`) or the AI plugin (`models`), and stops asking. `codes` and `earn` are recorded only (Codes has no module switch yet, and Exchange confirms earning); `vibe` turns nothing on; `skip: true` only stops asking | Real; never turns on Terminal or Desktop |
| `POST /panel/api/clipboard` `{ "on": true }` | The per-machine clipboard-sharing switch | Off by default, text only, kept in `<state>/panel.json`; while on, the daemon reads the clipboard and seals changes for the person's other machines, even when the window is closed |
| `POST /panel/api/send/auto-accept` `{ "on": true }` | Save items from the person's own machines without asking | Off by default, kept in `<state>/panel.json`; the daemon saves files to Downloads and puts clipboard text on the clipboard while the window is closed |
| `GET /panel/api/send/targets` | Your other active machines that have a receive key | Real for Network-paired machines |
| `GET /panel/api/send/inbox` | Pending encrypted items | Real; the envelope remains ciphertext until you accept |
| `GET /panel/api/send/key` | This machine's receive key for opening an accepted envelope | Real; loopback panel token required |
| `POST /panel/api/files` `{ "target_node": "lnk_…", "envelope": "…" }` | Sends an already encrypted item to one of your other machines | Direct on the same network when it can, otherwise uploaded in parts through the relay; 20 MB file limit |
| `POST /panel/api/files/:id/accept` | Gets the pending envelope after you choose Accept | Real; the window opens it locally and downloads it |
| `POST /panel/api/files/:id/decline` | Removes a pending item | Real |
| `POST /panel/api/files/:id/complete` | Removes an accepted item after the browser download starts | Real |
| `POST /panel/api/send/clipboard-hold` | Pauses automatic clipboard sync while the window sends or receives clipboard text by hand; returns `{ "hold": "clh_…" }` | Real; at most 8 at once (`409` beyond), each ends by itself 30 s after it was taken or last renewed, and after 2 min at most |
| `POST /panel/api/send/clipboard-hold/:id` | Renews that pause for another 30 s while the window still works on the transfer (it does so every 10 s), so a slow relay does not end it early | `404` when that pause already ended; a renewal never starts it again |
| `POST /panel/api/send/clipboard-hold/:id/before` | Reads the clipboard's change count in that pause, just before the window writes received text itself | `404` when that pause already ended |
| `POST /panel/api/send/clipboard-hold/:id/landed` | Body `{ "text": "…" }`: whether the window's write reached the clipboard, by the daemon's own rule below; returns `{ "landed": true }` or `false`; a write that overlapped another one (a second Accept, or the daemon's own write) is `false`, since the change could be either's; `{ "landed": false, "checked": false }` when Link cannot read this clipboard at all, and the window then saves the text as a file | `409` when that pause ended (or `before` was not called in it), never a yes: the window then leaves the item waiting |
| `DELETE /panel/api/send/clipboard-hold/:id` | Ends that pause only; sync starts again from what is on the clipboard now, so the text just moved is not sent again | `404` when that pause already ended; it never ends another one |

`state.clipboard` and `state.auto_accept` are the two per-machine switches; both are `false` until the person turns
them on, and `panel.json` keeps them with the capability switches. The daemon keeps the transfer loop running without
the window: with auto-accept on it opens each item from this account's own machines, saves a file or note to
`~/Downloads` (never replacing an existing file) and reports the save in activity; with clipboard sharing on it does
the same for copied text, and seals each new clipboard change for the person's other machines. Clipboard text is
capped at 64 KB and is never sent in clear. The daemon finishes a received clipboard item only when the clipboard
really changed: on macOS and Windows its change count must have advanced, and with the X11 or Wayland tools the text
must read back the same. Otherwise the item stays waiting in the window. The window's own Accept of clipboard text
asks the daemon the same question (`before`, then `landed`) and finishes the item only on a yes. An item granted by another account through machine access stays in
`send/inbox` for a person to answer, even when auto-accept is on.

A direct transfer on the same network is queued in memory by this machine's listener and appears in `send/inbox`
beside the relay's items; the listener accepts only an HMAC from the owner's LAN secret, so another machine on the
network cannot put anything there. A granted transfer from another account uses the same listener with Network's
signed `send` grant, and always waits for the person.

`state` omits what the Link cannot fill truthfully: `devices` (the paired account's machine list is not read here),
`gpu` (no GPU detection), and `earnings_today`. `activity` is the Link's own record of what it saw (an approval
waiting or answered, a pause, a share, a capability), newest first, at most 30.
Each job handed to this machine adds one assignment receipt: who handed it over (you, another person, or machine
`lnk_…` through a grant, which may be another person's), this machine's name, the agent and model of a Codes task (or the artifact of any other job),
and accepted or refused with the reason, e.g. `Job handed over by you · to studio · Claude Code, model opus ·
accepted`. A resent job frame, or a relayed job sent again with the same id by the machine that sent it, adds none;
another machine sending an id already in use gets a refused receipt of its own. A job refused because the worker
was not ready or shutting down is not remembered, so its next frame is decided again and writes its own receipt. The
prompt, folder and other
arguments are never repeated there.
An accepted receipt links to its work, read again on every `state`: `watch` is its Codes task's page (the task that job
named when it was accepted, `https://openvibe.codes/tasks/tsk_…`, kept after it ends, never looked up by an id another
job held before), and `stop`, only while the worker has the job
admitted or running, is `receipt:<n>`, the number of that acceptance, which `POST /panel/api/running/:id/stop` takes
and stops the way Running's Stop does. It stops the job that receipt accepted and nothing else: once a later job is
accepted under the same id (or the line is gone), that Stop is refused with 409 and stops nothing, even from a window
drawn before. A receipt's Stop for a job that ended since the window was drawn is refused with 409 as Running's is.
A refused receipt has neither, even when another job holds its id, and a later accepted receipt for the
same id takes the links from an older line. The window shows them as Watch and Stop on the line.

`roles` are the machine's roles from the hub (`codes.worker`, `desks.host`, `ai.host`, `bot.robot`), as the owner picked
them on OpenVibe.Network, each in one of five states with a plain note: `assigned` (nothing for it is set up on this
computer), `configured` (set up here but not verified ready now: the plugin is starting, down or faulted, no model is
ready, jobs cannot run in a sandbox, or a restarted computer plugin has not said its level yet), `on` (only when it is
verified ready now: the job worker started, a ready
computer plugin offering desks, a ready model server, a ready robot driver), `off` (off in this computer's settings: the
worker is off, the window's desk or AI models switch is off, or the computer is at level observe for desks; or the
computer is paused or stopped from OpenVibe.Bot) and `unknown` (a role this version does not know, or, with
`last_known`, the link to the hub is down or its config has not come since the last connect, so the list is the last one
it sent). The window only shows them; the local configuration always wins, and showing a role turns nothing on.

`codes` is the desktop's Codes module: `agents` are the coding CLIs on this machine, read the way OpenVibe.Codes reads
them (installed on PATH, signed in by the CLI's own login file, the version the binary reports); `tasks` are the jobs
the Codes worker ran here today, kept in `<state>/codes-tasks.json` so an ended task still shows after a restart. A
folder under the home directory is written as `~/…`, and a task's link is only ever
`https://openvibe.codes/tasks/<id>`.

## Capabilities

Each card is a permission switch the daemon already has, from the `computer` plugin's `describe` (`terminal`, `files`,
`screen`, `input`, `browser`, `desk`) and the `ai` plugin (`ai`). A switch is **on** when the plugin offers it, the
computer is not at level `observe`, and it was not turned off here.

Turning one **off** adds a local restriction the Link enforces itself: a command of that kind is refused with
`not_allowed` before it reaches the plugin. Turning it **on** removes only that restriction; it never grants more than
the plugin already offers, and it cannot raise the computer's level.

**Desktop (`desk`) and Terminal (`terminal`)** turn on only by their own switch, after the window says in plain words
what that means (the capability's `confirm` text); the first-run answer never turns them on. They were gated until
the 11-05 review's fixes landed (Link #102-#104, 2026-11-06); [computer.md](computer.md) says what a program run at
`trusted` can reach. At level `observe` nothing can be turned on from the panel: the level is set on the machine.

## Analytics

Link's desktop window can report one anonymous page event (`site: openvibe.link`, `route: /panel`, `client_class:
link`, `device_class: desktop`, `kind: page`) to the network's analytics ingest each time the panel page opens. It is
off by default: `config.json` must set `analytics.enabled`, and the bearer token is read from
`analytics.token_env` (default `OPENVIBE_ANALYTICS_TOKEN`) in the daemon's environment, never from the config file.
The default endpoint is `https://openvibe.network/api/v1/analytics/ingest`. Without the token the panel still runs
and nothing is sent; a failed send never affects the window.
