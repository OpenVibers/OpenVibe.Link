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
  too), has its attempt ended by the rule below and is tried again; Stop ends it at once.
- The source runs only while some place is still going: once every place has ended (`failed`, `refused` or
  `stopped`), the source is stopped too and `Run` returns, with nothing of the run left working.
- There is no number of places anywhere in the code.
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

A rule left at zero in `Options.Backoff` takes the default above, and the longest pause is never shorter than the
first.

**Addresses.** A place is an `rtmp://` or `rtmps://` address (Twitch always goes over rtmps, and Kick gets its
`/app`). Its name is resolved once for the run. Every address it resolves to must be public (the same test as
[link-egress](link-egress.md): `egress.Public`), or the place is `refused` with "this place is inside a network:
allow that in Link's panel on this machine". Only `Options.AllowPrivate` lifts that, and only Link's own panel on
this machine may set it, never a request from the web. A name that gets no answer the first time (a name server that
did not reply) is not refused: the place is `retrying` and asks again by the rules above. Link connects only to the checked address, so a name that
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
   name. It passes the RTMP handshake (C0, C1 and C2: 3073 bytes) through untouched, then reads the RTMP chunks and
   writes the key over the stand-in inside each command message. A key longer than about 100 bytes (Facebook's and
   Instagram's often are) is split over two of RTMP's first 128-byte chunks, and it is still found. The key and the
   stand-in are the same length, so every chunk keeps its size. Only a command whose last chunk has not come yet is
   held back, never a picture. After the first 64 KB it is a plain copy.
4. The place's answers go back to ffmpeg with the key put back to the stand-in, because a platform may answer
   "<key> is now published" (ffmpeg's own server does). So ffmpeg does not have the key even in what it reads.
5. `-rtmp_tcurl` carries the platform's real address without the key, as platforms that route by it expect.

What this does not cover: another program on the same machine that reads ffmpeg's command line could try to
connect to the relay before ffmpeg does. It could then publish its own picture to that place for that one attempt.
It would still never learn the key. Someone who can do that on your machine can already do more.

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
