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

SRT places come later. ffmpeg's SRT takes its passphrase and stream ID only as options, so they need a way of their
own.

## Way A: OpenVibe first (the `restream-own` worker)

**This is a draft.** OpenRestream is building its half of the same plan on the branch
`claude/outputs-on-your-own-machine`. Both halves build against this text, and Link's tests use a fake of it
(`internal/restream/ownworker_test.go`). It is plain HTTPS from the machine to openre.stream, authorised in the
`Authorization` header by the machine's own node token, bought from OpenVibe.Network for the audience
`openvibe.restream` (the credential Link already has). The coordinator works out the person from that credential. A machine
never names a person, and it is given only that person's outputs.

- `POST /api/v1/own-workers/register`
  - Sends `{machine, version, run_key, here, can: {upload_kbps, encoders}}`. `run_key` is the public half of a P-256
    key made for this run (a JWK with `kty`, `crv`, `x`, `y`), kept only in memory. `here` is
    `[{name, platform}]` for each place whose key is kept only on this machine and that is on: never its server or
    key. `encoders` is `copy`, `libx264` and, with the GPU, `h264_vaapi`. `upload_kbps` is 0 until measuring exists.
  - Answers `{worker_id, generation, lease_ms, report_ms}`. A restart registers again, with a new key and a new
    generation. The old generation's outputs are dead from then on.
- `GET /api/v1/own-workers/{worker_id}/outputs?generation=G`
  - Answers `{feed, outputs: [...]}`. `feed` is the one feed to read (way A) or `null` (way B: the local intake).
  - `feed` is RTMP (`rtmp://`, `rtmps://`) or SRT (`srt://`) on the coordinator's own host or a name under it.
    Anything else is refused, and ffmpeg reads it with `-protocol_whitelist` set to that protocol only, so an
    address from the network can never make ffmpeg open a file on this machine.
  - Each output is `{output_id, epoch, desired: "run"|"stop", order, platform, name, need, sealed | keys_here}`.
    `need` is empty (the picture as it is) or one of `low`, `medium`, `high`, `ultra`.
  - `sealed` is a `locker.envelope.v1` (openvibe-sdk/locker, opened here with `internal/lockeropen`), base64, with
    one people slot for the subject `{type: "restream-own", id: <worker_id>}` and the key `run_key`. It holds
    `{server, key}`. It is opened in memory and never written to disk. A key sealed to another run does not open,
    and that output alone is reported `failed`.
  - `keys_here: true` means the key lives only in Link's own store on this machine, matched by `name` and
    `platform`. OpenVibe knows only the platform's name and its state.
- `POST /api/v1/own-workers/{worker_id}/progress` every `report_ms` (about 5 s). This is also the heartbeat.
  - Sends `{generation, outputs: [{output_id, epoch, state, attempts, last_error, frame, out_ms, bitrate_kbps}]}`.
  - `409 {stale: [output_id]}`: that output's epoch is no longer this machine's. Link stops it at once and never
    starts that epoch again, even if a slower outputs answer still names it.
  - `401`, `403`, `404` or `410` on outputs or progress: the run is over. Link stops everything and
    `restream start` ends with the reason.
- `POST /api/v1/own-workers/{worker_id}/stop`
  - Sends `{generation, output_id, epoch, reason}`. It gives an output back before the lease ends, for example when
    the person turns the place off here.

**The epoch rule.** One output runs in one place at a time. The coordinator gives an output a new epoch only after
the old holder's lease has ended (no progress for `lease_ms`) or the old holder said stop. So a platform never gets
two streams. A machine that loses its connection stops its outputs when its own lease runs out, without waiting to
be told. Link does this: with no answered progress for `lease_ms` it stops every output. It starts them again from
the next outputs answer.

## Lend this machine

A person may lend their machine to somebody they name, so that somebody's places go out from it for free. The yes is
given only in Link's own panel on that machine (**Lend this machine**). It says:

- **For whom:** their OpenVibe name (`@sam` and `sam` are the same).
- **Places at most:** how many of their places may go out from here at once.
- **Upload at most:** what their places may send together, in Mbit/s. Empty means no limit of its own.
- **Hours:** from and to, on this machine's clock (it may pass midnight). Empty means any hour.
- **Ends:** when it ends by itself. **End now** ends it at any time.

The lends live in `<config>/restream-lends.json`, mode 0600. Nothing from the network writes them. `restream start`
reads them again at every report and tells OpenVibe in `register` and in every `progress` as
`lends: [{to, places, upload_kbps, hours, until, open, why}]`. An output of somebody else carries `for: <their name>`
in the outputs answer (empty `for` is the machine's own person). Link checks each one against the file here, not
against what OpenVibe says:

- Nobody it is not lent to, and nothing outside the hours or after the end: `refused`, with the reason.
- Their places go in their order. The first that fit in the places and the upload run; the rest are `waiting`
  ("waits: this machine is lent for 2 places at once"). The upload is what each place sent the last time it ran
  here. Under an upload limit, places that have not sent here yet start one at a time, each after the one before it
  is measured. A place that goes over it is stopped and waits until it fits again. The lender's own places are never
  counted against a lend, and a borrower's place never makes them wait.
- When a lend ends, is ended, or its hours are over, every one of that person's places stops within one report. It is
  given back with `POST …/stop` and the reason, so OpenVibe's server can carry it instead.
- A borrower's place goes only over `rtmps://` (Twitch always does) and only to a public address, even when the
  lender allowed home addresses for their own places. So the key is never readable on the lender's line, and a
  borrower can never send into the lender's home network.
- A borrower never has a key kept here (`keys_here`), and never an own command.

### What the lender can still find out

Link never shows, logs or stores a borrower's keys: they come sealed to that run, are opened in memory, and are written
only into the TLS connection to the platform. The panel and `restream status` show their places' names, states and
bitrates, never a server's key. But whoever controls a machine controls what runs on it. Somebody who wants to,
with a debugger, a changed build of Link or a look at the memory, could read a key while it is in use. They can always
see the video itself, which platforms it goes to and at what addresses, when and for how long, and how much it sends.
So a lend is for somebody you trust with your stream, not with your account. The borrower should reset their stream
keys after a lend they no longer trust.

The one sentence the borrower is told before they choose a friend's machine (OpenRestream's part, see below):

> Alex's machine sends your stream, and Link never shows Alex your keys, but whoever controls a machine can read what
> passes through it, so reset your stream keys when the lend ends.

(Alex is the lender here, and Sam the one who borrows.)

### What OpenRestream does (next)

The coordinator resolves each `lends[].to` to an account. It shows that person "Alex's machine" as a place to run in
"Where it runs", with the sentence above. It gives them outputs on this machine only while the last progress says the
lend is `open`, with `for` set to the name as the lender wrote it, and seals each key to this run. When it gets a
`/stop` with a lend reason, it moves that output to OpenVibe's machines.

## On a server without a screen

```sh
echo "$KICK_KEY" | openvibe-link restream add "Home Kick" --platform kick --server rtmps://ingest.example/app --need medium
openvibe-link restream list          # never the key
openvibe-link restream off "Home Kick"
openvibe-link restream start         # until Ctrl-C; --threads N for the processor, --server for another coordinator
openvibe-link restream status        # each output's state, attempts, last error and bitrate
```

`add` reads the key from stdin, never from the command line: there is no `--key`. The places live in
`<config>/restream-places.json`, mode 0600, like the Link's other secrets. `on` and `off` take effect within one
report while `start` runs. A place turned off here is given back with `POST …/stop` and the reason
"turned off on this machine". `start` needs ffmpeg. When it is missing, Link names the one command that installs
it here (`sudo apt-get install ffmpeg`, `brew install ffmpeg`, …).
