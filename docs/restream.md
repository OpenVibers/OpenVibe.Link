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
- **From the web (draft).** The answer of `GET /api/v1/own-workers/{worker_id}/outputs` gains
  `limits: {upload_kbps, day_gb, month_gb, places}`, checked by `Limits.Valid` before it is used. The progress
  report carries the `Flow`.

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

| Block | Fields (type, range, default) | What it does |
|---|---|---|
| `pass` | none | The picture as it is, copied. Nothing after it may change the picture. |
| `video` | `width` even 160–7680, `height` even 90–4320 (one alone keeps the shape), `fps` 1–120, `codec` h264 · hevc · av1 (h264), `kbps` 100–100000 (4500) | Another size, rate or codec. |
| `crop` | `shape` upright (9:16) · square, `at` 0 (left) to 1 (right) (0.5) | Upright or square from a wide source, with the crop placed. |
| `picture` | `picture` a .png or .jpg file name, `corner` top-left · top-right · bottom-left · bottom-right (top-left) | A picture on top. It is a bare name in Link's recordings folder, never a path. |
| `text` | `text` 1–80 letters, digits, spaces or `. ! ? # @ ( ) & + -`, `corner` as above | Text on top. No character that ffmpeg's filters read as syntax is allowed. |
| `sound` | `gain_db` -30 to 20 (0), `track` 0–7 (0) | Louder or softer, or another sound track (no music, another language). |
| `delay` | `seconds` 1–600 | Link holds the feed this long before this branch. It costs memory, not processor. |
| `record` | `name` 1–40 letters, digits or dashes, `format` mkv · mp4 · ts · flv · hls (mkv), `floor_gb` 0.5–10000 (5) | A file in Link's recordings folder (`<state>/recordings`), named for when it began: `show-2027-01-01-201505.mkv`. Two recordings in a recipe may not share a name and format (they would be one file). It waits when the disk has less than the floor free. |
| `send` | `places` place names, or `"*"` for every place no other branch names, `platforms` such as tiktok | Sends to places, by their names only. The addresses come from the places, under their rules (above). |
| `own` | `filter` one chain of ffmpeg video filters, without `;`, `[`, `]` or new lines | Own command: see below. |

- `captions` and `chat` are known names. They are refused for now with "captions made here come later" and "the one
  chat on top comes later". `srt` as a format is refused until SRT places come.
- **Own command.** An `own` block is read only from a recipe written on this machine (`restream.FromHere`: Link's
  panel, or a file given to `openvibe-link restream recipe check`). It is refused from the web ("never sent from
  the web") and in a shared recipe ("a shared recipe holds blocks only"). On an official machine it is refused too
  ("one of OpenVibe's machines"), and on a lent one ("lent to other people"). A machine counts as lent when it runs
  other people's jobs (`worker.serve_others`) or desks (`desk_isolation: "sandbox"`), or when its config cannot be
  read.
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
