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

## Recipes: what this machine does with the feed

The feed goes through OpenVibe once; the machine does the rest (`design-openre-one-system.md`, "The feed goes
through us, the device does the rest"). What it does is a **recipe**: branches, each a short list of blocks in an
order. For example: wide to Twitch and Kick, upright to TikTok, a copy on this disk.

**The recipe, version 1** (`restream.Parse`). It is JSON:
`{"version": 1, "name": "…", "branches": [{"name": "…", "blocks": [{"type": "…", …}]}]}`.

- There are 1 to 16 branches and 1 to 16 blocks in each. A name is 1 to 40 letters, digits, spaces, dots or dashes,
  and each branch has its own.
- The blocks that change the picture and the sound come first, each type once. After them come `record` and `send`,
  at least one of the two.
- A field is left out for its default. Anything else is refused in plain words: an unknown block, a field a block
  does not have, a value of the wrong kind or out of range. For example, `a crop block has no setting "width"`.
  A field that is given is a value, never the default: `"width": 0`, `"fps": 0`, `"floor_gb": 0`, `"codec": ""` or
  `null` are refused with `a video block's "width" is 0: leave it out for its default`. `at` 0, `gain_db` 0 and
  `track` 0 are values in range; only their `null` is refused.

| Block | Fields (type, range, default) | What it does |
|---|---|---|
| `pass` | none | The picture as it is, copied. Nothing after it may change the picture. |
| `video` | `width` even 160–7680, `height` even 90–4320 (one alone keeps the shape), `fps` 1–120, `codec` h264 · hevc · av1 (h264), `kbps` 100–100000 (4500) | Another size, rate or codec. |
| `crop` | `shape` upright (9:16) · square, `at` 0 (left) to 1 (right) (0.5) | Upright or square from a wide source, with the crop placed. |
| `picture` | `picture` a .png or .jpg file name, `corner` top-left · top-right · bottom-left · bottom-right (top-left) | A picture on top, where its block stands: before a `crop` it is cropped with the rest, after it it lies on what is left. It is a bare name in Link's recordings folder, never a path. |
| `text` | `text` 1–80 letters, digits, spaces or `. ! ? # @ ( ) & + -`, `corner` as above | Text on top. No character that ffmpeg's filters read as syntax is allowed. |
| `sound` | `gain_db` -30 to 20 (0), `track` 0–7 (0) | Louder or softer, or another sound track (no music, another language). |
| `delay` | `seconds` 1–600 | Link holds the feed this long before this branch. It costs memory, not processor. |
| `record` | `name` 1–40 letters, digits or dashes, `format` mkv · mp4 · ts · flv · hls (mkv), `floor_gb` 0.5–10000 (5) | A file in Link's recordings folder (`<state>/recordings`), named for when it began: `show-2027-01-01-201505.mkv`. Two recordings in a recipe may not share a name and format (they would be one file). It waits when the disk has less than the floor free. |
| `send` | `places` place names, or `"*"` for every place no other branch names, `platforms` such as tiktok | Sends to places, by their names only. The addresses come from the places, under their rules (above). |
| `own` | `filter` one chain of ffmpeg video filters, without `;`, `[`, `]` or new lines | Own command: see below. |

- `captions` and `chat` are known names. They are refused for now with "captions made here come later" and "the one
  chat on top comes later". `srt` is refused as a `record` format: SRT is a way to send to a place (above), not a file, so a branch
  sends to an SRT place with `send`.
- **Own command.** An `own` block is read only from a recipe written on this machine (`restream.FromHere`: Link's
  panel, or a file given to `openvibe-link restream recipe check`). It is refused from the web ("never sent from
  the web") and in a shared recipe ("a shared recipe holds blocks only"). On an official machine it is refused too
  ("one of OpenVibe's machines"), and on a lent one ("lent to other people"). A machine counts as lent when it runs
  other people's jobs (`worker.serve_others`), desks (`desk_isolation: "sandbox"`) or parties from OpenVibe's computer
  pool (`party_pool.enabled`), or when its config cannot be read. Nothing on a machine says yet whether it is one of
  OpenVibe's, so `recipe check` cannot refuse an own command for that reason. It takes the command as on a machine of
  one's own and says so in its notes: "Link cannot tell yet whether this is one of OpenVibe's machines". No plan runs
  yet (below).
- A shared recipe holds blocks only, never a key or an own command.

**The planner** (`restream.Make(recipe, places, device, now)`) is pure: it starts nothing and touches no file. It
gives the fewest ffmpeg processes:

- One process for each distinct delay. It reads the feed on its stdin once and decodes it once. A `split` gives each
  chain that changes the picture its own copy.
- One encode for each distinct need. Branches with the same blocks before `record` and `send` share it. The cost row
  says "shares upright's encode".
- The encode goes out through `tee` when it has more than one output: MPEG-TS on a pipe (fd 3, 4 …) for its places,
  and each recording. A copied picture needs no tee: each copy has an output of its own, because copying costs almost
  nothing.
- Places whose branch keeps the picture as it is read the feed itself. No process is added for them.
- Every place keeps its own small copy ffmpeg and key relay (above), so one place never touches another. ffmpeg's
  arguments are an array, never a shell line, and they never hold a key.
- It uses a graphics encoder (`_nvenc`, `_qsv`, `_vaapi`) when the device has one for that codec, else libx264,
  libx265 or libsvtav1.

**What each block costs** on this device (`Plan.Costs`, and `Plan.Total`). Each row has the branch, the block,
processor in % of one core, graphics encoders, upload, disk in GB an hour and memory. The numbers are estimates from
the picture's size and rate:

- A processor encode of 720p at 30 fps is about one core: hevc ×3, av1 ×2.
- One decode of 1080p30 is a quarter of a core.
- A graphics encode takes one encoder and 5% of a core.
- Each place takes 1% of a core and what it sends (the picture's rate, plus 160 kbit/s of sound when encoded).

`Plan.Notes` says what does not fit, before anything starts:

- "needs about 2 processor cores, this machine has 1".
- "sends about 21.2 Mbit/s, this machine measured 10.0 Mbit/s: the last places in your order wait".
- "up: record up waits: 20.0 GB free, the floor is 500.0 GB".

**Ready recipes** ([`internal/restream/recipes`](../internal/restream/recipes)):

- "Everywhere as it is".
- "Wide and upright": upright 720×1280 to TikTok and Instagram.
- "Keep a copy on my disk": mkv, with 5 GB kept free.
- "Low data": 720p30 at 2.5 Mbit/s.

```
openvibe-link restream recipe list
openvibe-link restream recipe show wide-and-upright [--places Twitch,Kick,TikTok] [--json]
openvibe-link restream recipe check my-recipe.json [--json]
```

`show` and `check` print each branch as one row of blocks, with what each costs on this machine, then the total and
the notes. They change nothing.

Not built yet:

- Running a plan in the sender, where a change to one branch while live leaves the other branches untouched.
- `recipe use`.
- Watching the free-space floor while recording.
- The panel's page.
- Taking a feed that carries every sound track: the sender's source keeps track 0 only today.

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
upload free. One test runs on the machine at a time (the lock file `restream-test.lock`): the panel's and the
terminal's refuse each other. A pause during either ends it (the terminal reads the stop latch as often as the service
does) and keeps nothing; the stop is read again under `restream.json`'s lock, so a pause before the result is written
keeps nothing, and a result written before the pause is kept and said. OpenRestream answers that route with `204` once
it has read the body, and keeps nothing. An answer that comes before the test has sent its bytes (a proxy, a sign-in
page, one whose body comes only after the bytes) measured nothing and is not kept: what counts is what had gone when
the answer's headers came.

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
  (how many places it carries, `restream.Fits` at 6 Mbit/s, 0 to 1000; OpenRestream keeps the last one), else with
  no body. **The heartbeat is the lease.**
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
  - Sends `{epoch, state, last_error, progress: {frames, fps, kbps, out_ms, bytes}}` when an output's state or error
    changes, and a live one's progress every 5 s. `frames` and `fps` are left out while ffmpeg counts none: ffmpeg 6
    with `-c copy` prints no `frame=` or `fps=` (or 0 for both) while the picture runs, so a place that sends never
    shows "0 fps". `out_ms` (ffmpeg's `out_time_us` / 1000) and `bytes` (its `total_size`) are this attempt's time and
    bytes sent, which OpenRestream shows instead; each is left out while it is 0.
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
here) are not carried by OpenRestream yet. Each place gets the picture as it is, unless its shape is made here
(below, "A place's shape").

### A place's shape

Off until the person's machine runs Link with `OPENVIBE_LINK_SHAPES=on` in its environment (for the service too).
Off, every place gets the picture as it is, as before.

On, each output's `destination.shape` (OpenRestream's `shapeOf`: `{picture, fit, crop_x, crop_y, width, height, fps,
video_kbps, audio_kbps, encoder_preset, keyframe_frames}`) becomes the recipe's block "upright or square with a placed
crop" (`internal/restream/shape.go`, `Crop`):

- `picture` `as_is` (or no shape): the picture as it is, a copy.
- `upright` at 720x1280 or 1080x1920, `square` at 720x720 or 1080x1080: one encode with the same filter as
  OpenRestream's own worker (`shapeFilter`), so a place looks the same from either. `fit: crop` cuts the whole height
  of a wide picture (the whole width of a taller one) where `crop_x` (0 left to 100 right) and `crop_y` (0 top to 100
  bottom) place it, null in the middle. `fit: blurred_sides` shows the whole picture over its own blurred copy, made
  from a picture a sixteenth of the size and scaled up, never blurred at full size. `fps` null keeps the source's rate.
- Anything else (another size, a crop outside 0 to 100, a rate over 60, an unknown preset, a shape Link cannot read)
  fails that place alone, in plain words: a place is never sent in another shape than it asked for.

Places with the very same block share one encode, which reads the source once, like places with one quality. There is
no room limit here: every shape this machine can make in time is made.

**The test encode.** Before the first place of a block is sent, Link makes 4 s of a made-up 1080p picture at the
block's rate (30 when it keeps the source's) through that very encode, into nothing, once for each block while Link
runs. Slower than it plays, the place is `failed`: "this machine is too slow to make the upright picture (4s of it took
5.2s). This place is not sent, rather than sent in another shape; a lower quality or the graphics encoder may fit."
The test runs in that place's own turn, so the other places start at once, and a shaped encode that falls behind later
is dropped from the source like any slow reader: the places with the picture as it is never wait for it.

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
