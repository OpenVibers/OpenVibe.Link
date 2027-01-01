# Restream from your own machine

In OpenVibe's Restream tab, "Where it runs" will offer **My machine**: this computer or server sends your stream to
as many places as it can carry. OpenVibe sets no number of places. The plan is in
`design-openre-one-system.md`, "Your own restreaming, on your own machine". This page covers the Link half, in
[`internal/restream`](../internal/restream).

## What is built

**The sender** (`restream.New(opts).Run(ctx, source, places)`):

- One ffmpeg reads the source once and passes the picture on as it is (`-c copy`, MPEG-TS on its stdout).
- Link hands each chunk to every place. Each place has its own small ffmpeg that wraps the same bytes as FLV and
  publishes them. Copying costs almost no processor time, and it keeps each place on its own: one that fails is
  started again, and the others never notice. A place that falls behind is dropped and starts again. It never
  slows the source or the other places. A place that stops taking the stream, or never answers at all (over rtmps
  too; an SRT place that sends nothing back), has its attempt ended by the rule below and is tried again. The end
  of an attempt ends its relay too, and Stop ends it at once.
- The source runs only while some place is still going: once every place has ended (`failed`, `refused` or
  `stopped`), the source and every encode are stopped and waited for, and only then does `Run` return, with nothing
  of the run left working.
- There is no number of places anywhere in the code.
- **One extra encode for each need.** A place may ask for `low`, `medium`, `high` or `ultra`: OpenRestream's quality
  presets from `workers/restream/ffmpeg-args.js`, with the same bitrates, sizes and x264 presets. Every place with
  the same need shares one encode, which reads the source once. It starts with the first place that needs it and
  stops with the last. The encode runs on the GPU (`h264_vaapi` on `/dev/dri/renderD128`) when
  `openvibe-link desk check` reports `"encoder": "vaapi"`. Else it runs `libx264` on at most `Options.Threads`
  threads (2 by default, as OpenRestream's; `restream start --threads N`).
- `States()` gives each place's state in the person's order: `starting`, `live`, `retrying` (with the attempt
  count, the last error and the next try), `failed`, `refused` or `stopped`.

**Retries** use the rules OpenRestream's output runner learned (`workers/restream/output-runner.js`, defaults from
`server/config.js`):

| Rule | Default |
|---|---|
| First pause, then ×1.5 after each attempt | 5 s, at most 2 min |
| A place is live when ffmpeg reports a frame or output time | the live check |
| No answer within this time, or a place that takes nothing more for this long: stop that attempt | 20 s |
| A quick failure (shorter than this, never live) doubles the pause | 5 s |
| This many quick failures without ever going live: give up | 4 |
| Live this long: attempts and pause start again from zero | 30 s |
| Give up after this many attempts | 30 |

A rule left at zero (or below) in `Options.Backoff` takes the default above, and the longest pause is never shorter
than the first.

**Addresses.** A place is an `rtmp://`, `rtmps://` or `srt://host:port` address (Twitch always goes over rtmps,
and Kick gets its `/app`). Its name is resolved once for the run. A lookup that fails (a name server that did not
reply, or no such name) counts as one failed attempt: the place is `retrying` and looks the name up again after the
pause, by the rules above, so a passing DNS fault never fails the place for the whole run. Every address it resolves
to must be public (the same test as [link-egress](link-egress.md): `egress.Public`), or the place is `refused` with
"this place is inside a network: allow that in Link's panel on this machine". Only `Options.AllowPrivate` lifts
that, and only Link's own panel on this machine may set it, never a request from the web. Link connects only to the
checked address, so a name that resolves to a different address later cannot move the stream.

## Limits

The same limits for a person's machine and for an official one (`restream.Limits`; zero is no limit):

| Limit | JSON |
|---|---|
| Upload at most, in kbit/s | `upload_kbps` |
| Today (UTC) and this month, in GB (10^9 bytes) | `day_gb`, `month_gb` |
| Places at most | `places` |

- **Two sides, the stricter holds.** `SetLimits(here, web)`: `here` comes only from Link's own panel or config on
  this machine, `web` from the machine's owner on OpenVibe (for an official machine, the staff who own it). Field by
  field the smaller one holds, so the web can lower a limit set here but never raise it. Raising it is done here.
- **The sender holds them, within 2 s.** Once a second Link measures what comes in and what each place sends (over
  the last 5 s). Each place gets the picture as it comes in, so each uses what comes in. A limit is held by choosing
  how many places go, never by slowing a live stream. Places go in the person's order: the last ones wait, never the
  first. A place that waits is `waiting` with its reason in `waits`, for example "waits: the places before it use
  the upload limit of 6 Mbit/s (set on this machine)". It is not counted as a failed attempt. When the limit is
  raised, waiting places start again one a second.
- **One budget.** What goes out to a place is reserved in the Link's one usage file before it is sent (the browsing
  exit's `egress.Budget`, now with a day as well), 1 MB at a time. A crash overcounts at most that much for each
  place, and never undercounts. A day or month limit without that file makes every place wait: it cannot be held.
- **The picture.** `Flow()` is what the picture needs: `in_kbps`, `out_kbps`, the limit that holds, today's and
  this month's bytes, and every place with its state, `out_kbps` and `waits`. It never holds a key.
  `Report(ctx, looking, send)` sends it once a second while somebody looks, else every 10 s.
- **From the web (draft).** OpenRestream's heartbeat answer would gain `limits: {upload_kbps, day_gb, month_gb,
  places}`, checked by `Limits.Valid` before it is used. It has none yet.

Not built yet: a share of the measured upload, other limits at other hours, "leave room when somebody is using the
line", the small picture of each place, and the panel and web pages that set the limits and show them.

## Where the keys go, and where they never go

A stream key never appears on a command line, in a log, in an error or in a crash report. ffmpeg never sees it:

1. ffmpeg cannot take a key from anywhere but its command line. Even ffmpeg 7's `-/option file` only loads ffmpeg's
   own options, not the RTMP protocol's `rtmp_playpath`. Anything on a command line can be read by every user of
   the machine (`ps`, `/proc/<pid>/cmdline`).
2. So each attempt gets a random stand-in of the key's length. ffmpeg publishes with
   `-rtmp_playpath <stand-in>` to a relay that Link opens for that attempt on `127.0.0.1`. The relay takes exactly
   one connection, from that attempt's own ffmpeg, and then closes its port. The port and the stand-in are on
   ffmpeg's command line too, so another account that gets there first would have its own publish sent with the
   real key. The relay therefore asks the system whose socket it is (below) and closes any other one unread.
3. The relay connects to the checked address. For `rtmps://` Link does the TLS itself, with the platform's real
   name. It passes the RTMP handshake (C0, C1 and C2: 3073 bytes) through untouched, then reads the RTMP chunks and
   writes the key over the stand-in inside each command message. A key longer than about 100 bytes (Facebook's and
   Instagram's often are) is split over two of RTMP's first 128-byte chunks, and it is still found. The key and the
   stand-in are the same length, so every chunk keeps its size. Only a command whose last chunk has not come yet is
   held back, never a picture. After the first 64 KB it is a plain copy.
4. The place's answers go back to ffmpeg with the key put back to the stand-in, because a platform may answer
   "<key> is now published" (ffmpeg's own server does). So ffmpeg does not have the key even in what it reads.
5. `-rtmp_tcurl` carries the platform's real address without the key, as platforms that route by it expect.

**SRT places** (`srt://host:port`, `srt.go`) keep their stream ID and passphrase off the command line the same way.
ffmpeg's SRT takes both only as URL options, so it gets a random stand-in for each (16 and 32 characters, new for
every attempt) and calls a UDP relay on `127.0.0.1`. The relay takes the datagrams of that attempt's own ffmpeg only
(the same check; another process's are dropped), and sends them to the checked address:

1. In the handshake it writes the real stream ID into the stream ID extension (SRT sends each 4-byte word of it
   backwards).
2. The stream's keys travel wrapped (RFC 3394) with a key made from the passphrase (PBKDF2-HMAC-SHA1, 2048 rounds,
   the salt's last 8 bytes). The relay opens them with the stand-in and wraps the same keys with the real passphrase,
   in the handshake and in the key messages of a running stream. The place's answer gets the stand-in's copy back,
   so ffmpeg takes it as agreed.
3. The picture passes through as it is. ffmpeg encrypted it with keys the place can now open; the relay never sees
   it in the clear.

**Whose socket it is.** On Linux the relay finds the socket in `/proc/net/tcp` or `/proc/net/udp` (and their `6`
twins) and takes it only if `/proc/<ffmpeg's pid>/fd` holds it. On macOS it asks `lsof -p <ffmpeg's pid>`; without
lsof nothing is taken and the place is not sent to. On Windows there is no check: another account cannot read the
command line of this account's processes.

A place without a passphrase is sent without encryption, as OpenRestream does. The latency is the place's
`srt_latency_ms`, else 120 ms; packets are 1316 bytes. A refusal is said in plain words: "the place refused the
passphrase", "the place refused the stream ID" or "the place refused the connection". An SRT address with a query
(such as `?streamid=`) is refused, because that would put the stream ID on the command line. Addresses inside a
network are refused as for RTMP, unless the panel allows them. A real ffmpeg listening for SRT is the fake platform in
`srt_test.go`.

What this does not cover: another program on the same machine that reads ffmpeg's command line could try to
connect to the relay before ffmpeg does. It could then publish its own picture to that place for that one attempt.
It would still never learn the key. Someone who can do that on your machine can already do more.

## Measuring, and the panel

**The upload test** (`restream.MeasureUpload`) runs only when the person presses **Test my upload** in Link's panel,
or types `openvibe-link restream test` (`restream on` says in one line that it exists); nothing in Link starts it by
itself. It sends random bytes to `POST https://openre.stream/api/v1/own-workers/upload-test`
for 8 s (never more than 64 MB), with no credential, and counts them against the time until the answer. Bytes
still in a buffer when the 8 s end count only once they arrived. Both refuse it while Link is paused and while a
restream sends to a place (it would take the places' upload); the service on with no place to send to leaves the
upload free. The panel also refuses a second test while one runs. OpenRestream answers that route
with `204` once it has read the body, and keeps nothing.

**About N places** (`restream.Fits`) keeps a fifth of the upload free for everything else, at "your quality": what
one live place carries now, or 6 Mbit/s (1080p at 30 frames) before a stream says its own. `restream.Warning` is
the warning to show **before** starting on more places than that ("5 places are on, and your upload carries about 2
at 6 Mbit/s. Turn some off before you start, or the last ones will stutter."). It says nothing without a test. While the service sends, each heartbeat says the last test's "about N places" to
OpenRestream as `fits` (below), so OpenVibe's Restream tab can show it.

**Link's panel** has a "Restream" section: the ffmpeg it uses (or the one command that installs it), the source,
each place in its state with its last error (or, while it waits for a limit, why), the upload in use, where the keys
are kept ("Kept only on this machine" or "Sealed for this run"), the last test and "about N places", the warning, and
the **Allow places inside my network** switch, and **Send my streams from this machine** (below, "In Link's
service"). The switch is off by default,
asks before it turns on, and only the panel on this machine sets it.

**Two files in Link's state folder** join the panel and a running restream (`openvibe-link restream start`):

- `restream.json` (0600): `{allow_private, send, upload: {kbps, at}}`. Only the panel (and, for `send`,
  `restream on|off`) writes it, each change under `restream.json.lock` so one never loses another's; a missing or broken file
  is "everything off". `restream start` reads it once: `allow_private` into `Options.AllowPrivate`, and the last
  test, which it says before anything is sent ("Your upload test said 20 Mbit/s: about 2 places at 6 Mbit/s."). When
  OpenRestream hands over more places than that, it prints `restream.Warning` once for each new count.
- `restream-now.json` (0600): what a running restream writes every few seconds, from `Sender.Snapshot`: `{source:
  "openvibe"|"here", keys: "sealed"|"here", places: [State], upload_kbps, quality_kbps, at}`. It holds no key and no
  address. Older than 15 s, it means nothing sends, and `restream start` removes it when it ends. It writes it after
  every heartbeat and every 5 s on its own, even while a request to OpenRestream still waits for its answer, with the
  outputs it holds now (not the earlier epochs). The upload in use is the bytes the relays
  send to the places, counted with the Link's one budget.

## Installing ffmpeg

Link uses the `ffmpeg` on `PATH`. `install.sh --restream` installs it when it is missing, with the first of apt,
dnf (`ffmpeg-free`), pacman, zypper, apk and brew that it finds, and says so in one line. When that fails it goes on
without it, and `--no-ffmpeg` leaves it out; Link's service then waits for ffmpeg and tries again every minute. Without
one, the panel (`restream.FindFFmpeg`), `restream status` and the installer say the one command for this system: `sudo apt install ffmpeg` (Debian, Ubuntu, Raspberry
Pi OS), `sudo dnf install ffmpeg-free` (Fedora), `sudo pacman -S ffmpeg` (Arch), `sudo apk add ffmpeg` (Alpine),
`sudo zypper install ffmpeg` (openSUSE), `brew install ffmpeg` (macOS), `winget install --id Gyan.FFmpeg -e`
(Windows), `sudo pkg install ffmpeg` (FreeBSD). Anywhere else (RHEL and its kin need EPEL and RPM Fusion first) it
points to ffmpeg.org. A test holds Link's list and install.sh's `ffmpeg_hint` together.

For a server, [`deploy/restream/Dockerfile`](../deploy/restream/Dockerfile) is the Link binary and Debian's ffmpeg,
run as an unprivileged user with its pairing in a `/data` volume. It only connects out, so it is for way A.


## Way A: OpenVibe first (OpenRestream's own machines)

Link speaks OpenRestream's `server/api/own-machines.js` (OpenRestream #667, off there until `OPENRE_OWN_MACHINES`).
It is plain HTTPS from the machine to openre.stream. Every call carries the Link's node token in the
`Authorization` header: audience `openvibe.openre`, capability `openre.output.write`, `on_behalf_of` the machine's
owner. OpenRestream learns the Link and the person from the token. A machine never names a person, and it is given
only that person's outputs. `internal/restream/openre_test.go` runs this against OpenRestream itself.

- `POST /api/v1/own-machine/register`
  - Sends `{seal_key, name, release}`. `seal_key` is the public half of an X25519 key made for this run (32 bytes,
    base64url), kept only in memory. `name` is the machine's host name, `release` Link's version.
  - Answers `201 {machine: {id, …}, heartbeat_ms, lease_ms}` (2000 and 15000 by default). Signing in again ends the
    Link's earlier run, and its outputs come back with a new epoch. So one `restream start` runs on a machine at a
    time: a second one is refused while the first runs (a lock on `restream-start.lock` in the state folder, which
    the system lets go when the process ends). Two would end each other's run at every heartbeat.
  - Link never holds outputs longer than the `lease_ms` it was granted: it only ever cuts it, to 10 minutes. An
    answer without a `lease_ms` (or with 0 or less) is refused and the run ends before any output starts: Link never
    makes a lease up. It cuts `heartbeat_ms` instead, to at most a fifth of
    `lease_ms`, so at least three heartbeats fit before it stops its outputs (below) and two may be lost. A
    `lease_ms` under 1000 ms is refused, because this machine sends a heartbeat at most every 200 ms.
  - `404 openre.own_machines_off`: not switched on there. `401`/`403`: the token is refused. Both end `restream start`
    with a plain reason. A `5xx` or `429` when signing in again during a run is tried again at the next heartbeat, as
    when OpenRestream cannot be reached.
- `POST /api/v1/own-machine/{id}/heartbeat` every `heartbeat_ms`, with `{fits}` once the person has run an upload test
  (how many places it carries, `restream.Fits` at 6 Mbit/s, 0 to 1000; OpenRestream keeps the last one) and `{lends}`
  ("Lend this machine", below; `restream start` and Link's service always say it), both in one body when both
  apply; a run with neither sends no body. **The heartbeat is the lease.**
  - Answers `{machine, outputs: [{id, epoch, session_id, state, desired: "run"|"stop", destination: {id, platform,
    name, server_url, srt_latency_ms, quality_preset, custom_…}, sealed: {stream_key, srt_passphrase}}]}`.
  - Link runs every output with `desired: "run"` and stops any it holds that is gone, is `stop`, or has another epoch.
    An output stopped because it is `stop` is reported `stopped` once, at the epoch listed: OpenRestream raises the
    epoch when a stream ends, so a `stop` at a higher epoch than the one held is that output's end too.
  - With no answered heartbeat for `lease_ms − 2 × heartbeat_ms` (at least half the lease), counted from when the
    last answered one was *sent*, Link stops every output and its feed by itself. A timer of its own does this, even
    while a heartbeat or a report is still waiting for its answer. So it has stopped before OpenRestream may give
    them to another machine, and a platform never gets two streams.
  - A late answer never stretches the lease: a heartbeat answered after that time renews nothing, and the outputs
    in an answer to a heartbeat sent before the lease ran out are not started. Outputs start again only from the
    answer to a heartbeat sent after that.
  - `404`: this run was let go (its lease ran out, or it said stop). Link stops everything, waits for its ffmpegs,
    and signs in again with a new key.
- `POST /api/v1/own-machine/{id}/outputs/{output}/report`
  - Sends `{epoch, state, last_error, progress: {frames, fps, kbps}}` when an output's state or error changes, and a
    live one's progress every 5 s. `frames` and `fps` are left out while ffmpeg counts none: ffmpeg 6 with `-c copy`
    prints no `frame=` or `fps=` (or 0 for both) while the picture runs, so a place that sends never shows "0 fps".
    A place is live once a `-progress` block has both its `out_time_us` and its bytes (`total_size`) past 0, never
    by its frames (`testdata/ffmpeg6-copy-progress.txt` is ffmpeg 6.1's own output). `state` is OpenRestream's: `starting`, `live`, `error` (retrying, or waiting for a
    limit), `failed` (also a refused place) or `stopped`.
  - An answer without `applied` (or a heartbeat answer without `outputs`) is not OpenRestream's: it counts as no
    answer, and the report is sent again. `{applied: false}`: that epoch is not this machine's any more. Link stops that output at once and never starts
    that epoch again, even if a heartbeat still names it. `404`: sign in again.
- `POST /api/v1/own-machine/{id}/stop` when `restream start` ends, after every ffmpeg of the run has stopped, so the
  outputs go back at once.

**The sealed keys** (`server/own-seal.js`, opened by `ownseal.go`). Each value is
`{alg: "X25519-HKDF-SHA256-A256GCM", epk, iv, ct, tag}`, base64url:

    key = HKDF-SHA256(X25519(epk, run key), salt "<epk>.<seal_key>", info "openre.own-machine.v1:<context>", 32 bytes)
    AES-256-GCM, 12-byte iv, the same info as additional data; context = "<machine>/<output>/<epoch>/stream_key"

So a key opens only on this run, for that output and that epoch. It is opened in memory, never written to disk,
and an output whose key does not open fails alone. `testdata/own-seal.json` holds values made by the real
`own-seal.js` (`node internal/restream/testdata/own-seal-fixture.js <OpenRestream checkout>` makes it again).

An SRT output's stream key is its stream ID; its `srt_passphrase` is sealed like the key (context
`…/<epoch>/srt_passphrase`) and opened in memory, and its `srt_latency_ms` is used. An empty `server_url` is
refused ("a place needs an rtmp://, rtmps:// or srt:// address"). Places added with `restream add` (keys kept only
here) are not carried by OpenRestream yet. Each place gets the picture as it is, because the heartbeat does not name a place's shape.

### The feed

OpenRestream gives a machine **no feed yet**: the heartbeat names each output's `session_id` and nothing to read it
from. Until it does, each output is reported `error` with "OpenRestream gives this machine no feed of the stream
yet", and nothing is sent. Link is ready for this proposal:

- Each heartbeat output gains `feed: "/api/v1/own-machine/{id}/sessions/{session_id}/feed"`, this machine's own
  route on the same origin. Link takes no other address.
- `GET` on it, with the same node token in `Authorization`, answers `200 video/x-flv`: that live session's picture
  and sound as they came in (the bytes of its internal HTTP-FLV), for as long as the session is live. `404` when the
  machine was let go or carries no output of that session.
- Link pulls it itself, so the token never reaches ffmpeg's command line, and pipes it into the one source ffmpeg
  (`-f flv -i pipe:0`). Every output of one session shares that one pull. It is opened again after a pause if it
  ends, and stops with the session's last output.

## Lend this machine

A person may lend their machine to somebody they name, so that somebody's places go out from it for free. The yes is
given only in Link's own panel on that machine (**Lend this machine**). It says:

- **For whom:** their OpenVibe name (`@sam` and `sam` are the same).
- **Places at most:** how many of their places may go out from here at once.
- **Upload at most:** what their places may send together, in Mbit/s. Empty means no limit of its own.
- **Hours:** from and to, on this machine's clock (it may pass midnight). Empty means any hour.
- **Ends:** when it ends by itself. **End now** ends it at any time.

The lends live in `<config>/restream-lends.json`, mode 0600. Nothing from the network writes them. `restream start`
reads them again at every heartbeat and tells OpenRestream in `register` and in every heartbeat as
`lends: [{to, places, upload_kbps, hours, until, open, why}]`. Proposed for OpenRestream, like `feed`: an output of
somebody else carries `for: <their name>` in the heartbeat answer (no `for` is the machine's own person). Link checks
each one against the file here, not against what OpenRestream says:

- Nobody it is not lent to, and nothing outside the hours or after the end: reported `failed`, with the reason
  ("this machine is not lent to sam").
- Their places go in the heartbeat's order. The first that fit in the places and the upload run; the rest are
  reported `error` and wait ("waits: this machine is lent for 2 places at once"). The upload is what each place sent
  the last time it ran here. Under an upload limit, places that have not sent here yet start one at a time, each
  after the one before it is measured. A place that goes over it is stopped and waits until it fits again. The
  lender's own places are never counted against a lend, and a borrower's place never makes them wait. The limits
  set on this machine for all its places (above) hold for a borrower's places too.
- When a lend ends, is ended, or its hours are over, every one of that person's places stops at the next heartbeat,
  answered or not. It is reported `failed` with the reason, so OpenRestream can carry it another way. Link never
  sends `…/stop` for it: that ends the whole machine's run.
- A borrower's place goes only over `rtmps://` (Twitch always does) and only to a public address, even when the
  lender allowed home addresses for their own places. So the key is never readable on the lender's line, and a
  borrower can never send into the lender's home network. An `srt://` place is refused too, because its stream ID
  crosses the line in the clear.
- A borrower's key always comes sealed to the run. A borrower never has a key kept here (`restream add`), and never
  an own command.

### What the lender can still find out

Link never shows, logs or stores a borrower's keys: they come sealed to that run, are opened in memory, and are written
only into the TLS connection to the platform. The panel and `restream status` show their places' names, states and
bitrates ("for sam"), never a server's key. But whoever controls a machine controls what runs on it. Somebody who
wants to, with a debugger, a changed build of Link or a look at the memory, could read a key while it is in use. They
can always see the video itself, which platforms it goes to and at what addresses, when and for how long, and how
much it sends. So a lend is for somebody you trust with your stream, not with your account. The borrower should reset
their stream keys after a lend they no longer trust.

The one sentence the borrower is told before they choose a friend's machine (OpenRestream's part, see below):

> Alex's machine sends your stream, and Link never shows Alex your keys, but whoever controls a machine can read what
> passes through it, so reset your stream keys when the lend ends.

(Alex is the lender here, and Sam the one who borrows.)

### What OpenRestream does (next)

The coordinator resolves each `lends[].to` to an account. It shows that person "Alex's machine" as a place to run in
"Where it runs", with the sentence above. It gives them outputs on this machine only while the last heartbeat says
the lend is `open`, with `for` set to the name as the lender wrote it, and seals each key to this run. When a
borrower's output is reported `failed` with a lend's reason, it moves that output to OpenVibe's machines.

## In Link's service

**Send my streams from this machine** is one switch, off to begin with. It is kept in `restream.json` (`send`) and
set only on this machine: the panel's Restream section, `openvibe-link restream on|off`, or `install.sh --restream`
(the person's own command, which pairs, installs and turns it on in one go). Nothing from the web sets it.

- **On:** Link's running service (the Linux or macOS service, the Windows service, or the Windows user-session start)
  runs the same own worker as `restream start`, in its own process. A run that ends with an error starts again after
  a pause of 5 s that doubles up to 5 minutes, and from 5 s again after a run that held a minute. After a restart or
  a reboot the service reads the switch and starts it by itself.
- **Off:** the service notices within 2 s and ends the run. RunOwn stops every output, waits for every ffmpeg, and
  hands the outputs back with its stop call before it returns. The service stopping does the same.
- **The kill switch holds it too:** `openvibe-link stop`, Pause everything, or the owner's stop from the network
  ends the run at once the same way, and while a stop is latched nothing is sent, the switch kept as it is. A node
  that starts with the stop latched (a reboot after `stop`) starts stopped: it sends only after `openvibe-link resume`.
- **Waiting:** without ffmpeg, the switch waits. The panel and `restream on` say the one command that installs it, the
  log says it once, and Link tries again every minute. A machine not yet added to OpenVibe, or a `restream start`
  by hand, waits the same way.
- **What it waits for:** the service writes it to `restream-waits.json` in the state folder each time it changes (no
  key, no token, no address), and removes it when the switch goes off or the service ends. `restream status` and the
  panel read it while nothing sends: "On. It waits for ffmpeg: sudo apt install ffmpeg. Link tries again every
  minute.", "On. It waits for this machine to be added to OpenVibe: …", "On. It waits: everything is stopped on this
  machine. It sends again after: openvibe-link resume", "On. It waits: `openvibe-link restream start` runs by hand
  here. …", or "On. The last try ended (…). Link starts it again in 20s.". Off, they say "Off. Turn it on with:
  openvibe-link restream on" (the panel: "with the switch above"). `restream status --json` adds `on`, and while it
  waits `waits` (`ffmpeg`, `pairing`, `stop`, `by-hand`, `restart`, `starting`, or `service` when Link's service is
  not running here, whatever wait it left behind) and `do`. A switch it cannot read (the state folder is the
  service's own: run it with sudo) is an error, never "Off".
- **One lock for both:** `restream-start.lock` in the state folder of the home this Link uses. It says who holds it
  (written under `restream-start-who.lock` before anyone can find it taken), so `restream start` says "Link's
  service already sends your streams from this machine" and ends while the service sends.

## On a server without a screen

```sh
echo "$KICK_KEY" | openvibe-link restream add "Home Kick" --platform kick --server rtmps://ingest.example/app --need medium
openvibe-link restream list          # never the key
openvibe-link restream off "Home Kick"
openvibe-link restream on            # Link's service sends from now on, and after every restart (off: hands it all back)
openvibe-link restream start         # by hand, for a try, until Ctrl-C; --threads N, --server for another coordinator
openvibe-link restream status        # on or off and what it waits for; sending: each output's state, attempts, last error and bitrate
```

`add` reads the key from stdin, never from the command line: there is no `--key`. The places live in
`<config>/restream-places.json`, mode 0600, like the Link's other secrets. `start` does not send to them yet:
OpenRestream has no way to hand this machine a place whose key it does not hold. Commands that change the places
take turns (a lock file beside them), so an `add` and an `off` at once never lose each other's change. `start` needs
ffmpeg. When it is missing, Link names the one command that installs it here (`sudo apt-get install ffmpeg`, `brew
install ffmpeg`, …).
