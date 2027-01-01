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
  slows the source or the other places.
- There is no number of places anywhere in the code.
- `States()` gives each place's state in the person's order: `starting`, `live`, `retrying` (with the attempt
  count, the last error and the next try), `failed`, `refused` or `stopped`.

**Retries** use the rules OpenRestream's output runner learned (`workers/restream/output-runner.js`, defaults from
`server/config.js`):

| Rule | Default |
|---|---|
| First pause, then ×1.5 after each attempt | 5 s, at most 2 min |
| A place is live when ffmpeg reports a frame or output time | the live check |
| No answer within this time: stop that attempt | 20 s |
| A quick failure (shorter than this, never live) doubles the pause | 5 s |
| This many quick failures without ever going live: give up | 4 |
| Live this long: attempts and pause start again from zero | 30 s |
| Give up after this many attempts | 30 |

**Addresses.** A place is an `rtmp://` or `rtmps://` address (Twitch always goes over rtmps, and Kick gets its
`/app`). Its name is resolved once for the run. Every address it resolves to must be public (the same test as
[link-egress](link-egress.md): `egress.Public`), or the place is `refused` with "this place is inside a network:
allow that in Link's panel on this machine". Only `Options.AllowPrivate` lifts that, and only Link's own panel on
this machine may set it, never a request from the web. Link connects only to the checked address, so a name that
resolves to a different address later cannot move the stream.

## Where the keys go, and where they never go

A stream key never appears on a command line, in a log, in an error or in a crash report. ffmpeg never sees it:

1. ffmpeg cannot take a key from anywhere but its command line. Even ffmpeg 7's `-/option file` only loads ffmpeg's
   own options, not the RTMP protocol's `rtmp_playpath`. Anything on a command line can be read by every user of
   the machine (`ps`, `/proc/<pid>/cmdline`).
2. So each attempt gets a random stand-in of the key's length. ffmpeg publishes with
   `-rtmp_playpath <stand-in>` to a relay that Link opens for that attempt on `127.0.0.1`. The relay takes exactly
   one connection and then closes its port.
3. The relay connects to the checked address. For `rtmps://` Link does the TLS itself, with the platform's real
   name. It passes the RTMP handshake (C0, C1 and C2: 3073 bytes) through untouched, then writes the key over the
   stand-in in the connect and publish commands. It holds back only bytes that could be the start of the stand-in,
   so a command never waits. After the first 64 KB it is a plain copy.
4. `-rtmp_tcurl` carries the platform's real address without the key, as platforms that route by it expect.

What this does not cover: another program on the same machine that reads ffmpeg's command line could try to
connect to the relay before ffmpeg does. It could then publish its own picture to that place for that one attempt.
It would still never learn the key. Someone who can do that on your machine can already do more.

## Measuring, and the panel

**The upload test** (`restream.MeasureUpload`) runs only when the person presses **Test my upload** in Link's panel;
nothing in Link starts it by itself. It sends random bytes to `POST https://openre.stream/api/v1/own-workers/upload-test`
for 8 s (never more than 64 MB), with no credential, and counts them against the time until the answer. Bytes
still in a buffer when the 8 s end count only once they arrived. The panel refuses it while Link is paused, while a
restream sends (it would take the places' upload), or while another test runs; a pause during the test ends it at
once and keeps nothing. OpenRestream answers that route with `204` once it has read the body, and keeps nothing. An
answer that comes before the test has sent its bytes (a proxy, a sign-in page) measured nothing and is not kept.

**About N places** (`restream.Fits`) keeps a fifth of the upload free for everything else, at "your quality": what
one live place carries now, or 6 Mbit/s (1080p at 30 frames) before a stream says its own. `restream.Warning` is
the warning to show **before** starting on more places than that ("5 places are on, and your upload carries about 2
at 6 Mbit/s. Turn some off before you start, or the last ones will stutter."). It says nothing without a test.

**Link's panel** has "Restream from this computer": the ffmpeg it uses (or the one command that installs it), the
source, each place in its state with its last error, the upload in use, where the keys are kept, the last test and
"about N places", the warning, and the **Allow addresses inside my network** switch. The switch is off by default,
asks before it turns on, and only the panel on this machine sets it.

**Two files in Link's state folder** join the panel and a running restream (`openvibe-link restream start`):

- `restream.json` (0600): `{allow_private, upload: {kbps, at}}`. Only the panel writes it; a missing or broken file
  is "everything off". A running restream reads `allow_private` into `Options.AllowPrivate`.
- `restream-now.json` (0600): what a running restream writes every few seconds, from `Sender.Snapshot`: `{source:
  "openvibe"|"here", keys: "sealed"|"here", places: [State], upload_kbps, quality_kbps, at}`. It holds no key and no
  address. Older than 15 s, it means nothing sends. The upload in use is the bytes handed to the places' ffmpegs,
  before each platform's framing.

## Installing ffmpeg

Link uses the `ffmpeg` on `PATH` and installs nothing. Without one, the panel (`restream.FindFFmpeg`) and
`install.sh --restream` say the one command for this system: `sudo apt install ffmpeg` (Debian, Ubuntu, Raspberry
Pi OS), `sudo dnf install ffmpeg-free` (Fedora), `sudo pacman -S ffmpeg` (Arch), `sudo apk add ffmpeg` (Alpine),
`sudo zypper install ffmpeg` (openSUSE), `brew install ffmpeg` (macOS), `winget install --id Gyan.FFmpeg -e`
(Windows), `sudo pkg install ffmpeg` (FreeBSD). Anywhere else (RHEL and its kin need EPEL and RPM Fusion first) it
points to ffmpeg.org. A test holds Link's list and install.sh's `ffmpeg_hint` together.

For a server, [`deploy/restream/Dockerfile`](../deploy/restream/Dockerfile) is the Link binary and Debian's ffmpeg,
run as an unprivileged user with its pairing in a `/data` volume. It only connects out, so it is for way A.

SRT places come later. ffmpeg's SRT takes its passphrase and stream ID only as options, so they need a way of their
own.

## Way A: OpenVibe first (the `restream-own` worker)

**This is a draft.** OpenRestream is building its half of the same plan on the branch
`claude/outputs-on-your-own-machine`. Both halves build against this text, and Link's tests use a fake of it. It is
plain HTTPS from the machine to openre.stream, authorised by the Link's device credential in the `Authorization`
header (the same credential Link already has). The coordinator works out the person from that credential. A machine
never names a person, and it is given only that person's outputs.

- `POST /api/v1/own-workers/register`
  - Sends `{machine, version, run_key, can: {upload_kbps, encoders}}`. `run_key` is the public half of a P-256 key
    made for this run, kept only in memory.
  - Answers `{worker_id, generation, lease_ms, report_ms}`. A restart registers again, with a new key and a new
    generation. The old generation's outputs are dead from then on.
- `GET /api/v1/own-workers/{worker_id}/outputs?generation=G`
  - Answers `{feed, outputs: [...]}`. `feed` is the one feed to read (way A) or `null` (way B: the local intake).
  - Each output is `{output_id, epoch, desired: "run"|"stop", order, platform, name, sealed | keys_here}`.
  - `sealed` is a `locker.envelope.v1` (openvibe-sdk/locker, opened here with `internal/lockeropen`) sealed to
    `run_key`, holding `{server, key}`. It is opened in memory and never written to disk.
  - `keys_here: true` means the key lives only in Link's own store on this machine. OpenVibe knows only the
    platform's name and its state.
- `POST /api/v1/own-workers/{worker_id}/progress` every `report_ms` (about 5 s). This is also the heartbeat.
  - Sends `{generation, outputs: [{output_id, epoch, state, attempts, last_error, frame, out_ms, bitrate_kbps}]}`.
  - `409 {stale: [output_id]}`: that output's epoch is no longer this machine's. Stop it at once.
- `POST /api/v1/own-workers/{worker_id}/stop`
  - Sends `{generation, output_id, epoch, reason}`. It gives an output back before the lease ends, for example when
    the person turns the place off here.

**The epoch rule.** One output runs in one place at a time. The coordinator gives an output a new epoch only after
the old holder's lease has ended (no progress for `lease_ms`) or the old holder said stop. So a platform never gets
two streams. A machine that loses its connection stops its outputs when its own lease runs out, without waiting to
be told.
