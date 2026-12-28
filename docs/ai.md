# Your own models for your OpenVibe work

If you already run a model at home (Ollama, LM Studio or llama.cpp's server on a gaming PC or a spare box with a GPU),
OpenVibe can use it for your own work: Vibe's answers, an agent's thinking, a summary. It costs nothing. The machine
opens no port: its OpenVibe Link already connects out to OpenVibe.Bot, and the request comes back over that connection.
The prompt reaches your machine through OpenVibe.AI and OpenVibe.Bot. Whether it then stays on the machine is said only
after a privacy review has confirmed it ([below](#does-the-prompt-stay-here)).

## How it works

1. OpenVibe.AI, on your behalf, asks OpenVibe.Bot to run one chat completion on your machine (`bot.command@1` kind
   `ai`, contracts 0.219.0).
2. Bot sends it to your Link, but only for your own machine, and only when you turned on **Let my AI use this
   computer's models** on openvibe.link/machines. One person's request never goes to another person's machine.
3. The Link's `ai` plugin relays it to your model server, and the reply goes back the same way.

The plugin reaches one place only: the model server in its config. It reads nothing else on the machine and changes
nothing there. It runs one request at a time, because a model is heavy; another request is refused as busy, not
queued. The audit on Bot keeps the model and the token counts, never the text.

## Set it up

The installer does it with `--ai` (Link v0.28.0), added to the command openvibe.link/machines gives you or to an
install you already have. It says which model server answers, or how to get one:

```sh
curl -fsSL https://openvibe.link/install | sh -s -- --network … --pairing pair_… --code … --ai
```

`--ai-endpoint http://127.0.0.1:8090` names a server on another port (it implies `--ai`). `--ai` works with `--worker`,
`--computer` and `--desk-host` too, and a driver chosen later keeps it.

By hand, add the plugin to the Link's config (`config.json`):

```json
{ "plugins": [{ "name": "ai" }] }
```

With nothing else set, it uses the first of these that answers:

| Server | Address |
|---|---|
| Ollama | `http://127.0.0.1:11434` |
| LM Studio | `http://127.0.0.1:1234` |
| llama.cpp's server | `http://127.0.0.1:8080` |

It offers every model the server lists. Restart the Link (`openvibe-link restart`), then turn on **Let my AI use this
computer's models** for the machine on openvibe.link/machines.

| key | default | meaning |
|---|---|---|
| `endpoint` | the first that answers above | the model server's OpenAI-compatible base, without `/v1`; loopback, private or link-local only (a public host is refused before any connection) |
| `models` | everything the server lists | the models you offer (a list) |
| `max_tokens` | `2048` | the most one reply may be (at most 32768) |
| `timeout_s` | `180` | how long one reply may take (at most 900) |
| `offer` | off | the network offer, below |

## Run the models here (`serve`)

Since Link v0.79 (ai plugin 0.5.0) the plugin can run its models itself instead of reaching an Ollama or a
`llama-server` someone started by hand (plan §AD.23: the models, speech and checks OpenVibe's production host ran move
to the shared node and to people's own machines). Name them in the plugin's `serve` list:

```json
{ "serve": [
    { "model": "qwen2.5-1.5b-instruct" },
    { "model": "bge-small-en-v1.5" },
    { "alias": "my-model", "url": "https://huggingface.co/…/my-model-q4_k_m.gguf", "sha256": "…", "threads": 4, "ctx": 8192, "parallel": 2 }
] }
```

- **Models:** a catalog name (`qwen2.5-1.5b-instruct`, `llama-3.2-1b-instruct`, `bge-small-en-v1.5`), each pinned to
  Hugging Face's own sha256, or any GGUF given by its URL and sha256. A file that does not match its sha256 is never used.
- **Fetching:** each model is downloaded into the plugin's state folder, written whole and then moved into place. So is
  llama.cpp's pinned CPU build for this machine (x64 or arm64), checked the same way.
- **Running:** each model runs as its own `llama-server` on 127.0.0.1 at a free port (`--embedding` for an embedding
  model), held to its threads. Nothing listens beyond loopback: OpenVibe reaches the models through the Link's own
  connection, as before.
- **Health:** the plugin waits for `/health`, restarts a server that exits (with a backoff), and stops them all when it
  stops. Its status says what each model is doing: fetching, starting, ready, or why not.
- **Fit (plan 243):** the plugin measures before it does anything heavy. A download that would leave less than 512 MB
  free on the disk is not started (the size is the catalog's, or the server's Content-Length; a download that grows
  past it is stopped), and a model whose file is larger than the memory free now (`MemAvailable`) is not started:
  its weights would be read from the disk over and over. Either is a `problem` in words, and nothing is left behind.
  Each entry of `ai.serving` in `describe` carries `fit`: `file_mb`, `memory_free_mb` and `disk_free_mb` measured when
  it started (or when it was refused), `rss_mb` (the memory its `llama-server` holds now) while it runs, and `fits`.
  Only numbers measured on this machine are sent; one it cannot read (memory on a system without `/proc`) is left out.
  Bot passes them on to OpenVibe.AI with the rest of the machine's status.
- **Routing:** the `ai` command routes by model alias to that model's server; `models` narrows which of the ready ones
  are offered.
- **You keep working (AW-03):** each `llama-server` starts under `nice -n 10`, so it and every thread it makes run
  below the programs it shares a CPU group with, and its session group is lowered too (Linux's autogroup, where it is
  on). There a model that answers while you work answers more slowly; your programs get the CPU first. A nice value
  counts only inside its CPU group: with the cgroup cpu controller on (as systemd sets it up on the machine measured),
  the installed service runs in `system.slice` and your desktop in `user.slice`, each slice gets an equal share, and
  the model is **not** below your programs (measured below). Each running entry of `ai.serving` carries `nice`, the
  value read from the system while it runs (never the one asked for), and `nice_scope`: `machine` when no CPU group
  holds the server apart, so the nice counts against every program here, or `cgroup` when it counts only inside the
  server's own group. This is the priority only: a model's memory and disk use are what **Fit** measures.

  Measured by `plugins/ai/tests/test_attended.py`: a throwaway local model server (127.0.0.1 only) keeps 4 busy
  workers while it answers your own request, and your own CPU work shares one core with them. Someone at the keyboard
  pauses community requests, never your own; the answer carries a word only that run's local server knows; nothing
  beyond loopback is asked.

  | Platform | Where | You got, beside one model worker | Without this change |
  |---|---|---|---|
  | Linux x86_64 (Intel i7-10750H, 12 threads, kernel 7.0), 2026-12-22 | a test run already at nice 15 beside other work (the model held at 19) | 37% of the shared core vs 16% (2.4×) | 20% vs 20% (1.0×) |
  | Linux x86_64 (Intel i7-10750H, 12 threads, kernel 7.0), 2026-12-23 | the plugin's `Served` and the person in two sibling cgroups (cpu controller on, both at nice 15, the model held at 19), as the installed service and your desktop are | 49% of the shared core, the model the rest (1.0×) | the same: a nice value does not cross CPU groups |

  The test shares one CPU group between the person and the model; the second row is why that matters. Only the
  platform above was measured. At nice 0 against 10 the scheduler's weights give about 9× inside one group; that is
  arithmetic, not a measurement. `serve` runs llama.cpp's Linux builds only, so macOS and Windows have no served
  model to measure; Linux arm64 was not measured. A model server you start yourself (`endpoint`) runs at the priority
  you give it.

## Offer to the network

Your machine can serve other people's OpenVibe requests, and earn credits for it. It is off until you turn it on, and
it is opt-in for the caller too: only a request that asks for community capacity is ever placed here, because your
machine sees the prompt. Every such answer is labelled as coming from a community machine.

```json
{
  "plugins": [{
    "name": "ai",
    "offer": {
      "enabled": true,
      "models": ["llama3.1:8b"],
      "hours": { "start": "18:00", "end": "23:30", "tz": "Europe/Lisbon" },
      "concurrency": 2,
      "price": { "in_per_million": 0, "out_per_million": 0 },
      "audience": "everyone",
      "idle_only": true,
      "quiet_minutes": 5
    }
  }]
}
```

| key | default | meaning |
|---|---|---|
| `enabled` | `false` | offer this machine's models to the network |
| `models` | the models you serve | which of them may be used; the router only sends one it sees here |
| `hours` | all day | `{start, end, tz}` in 24-hour local time; an overnight window wraps, and start == end is all day |
| `concurrency` | `1` | how many replies may run at once, 1-8; another is refused as busy, never queued |
| `price` | `0` / `0` | credits per million input and output tokens; `0` volunteers the model |
| `audience` | `everyone` | `everyone`, `followers` (the owner's channel followers) or `group` (with a `group` id) |
| `idle_only` | `true` | pause the offer while the machine is in use (GPU busy, a game/OBS/Steam process, or you at the keyboard) |
| `quiet_minutes` | `5` | how long it must be quiet before the offer resumes |
| `busy_gpu_percent` | `20` | GPU utilization at or over this is "in use" |
| `busy_processes` | OBS, Steam, Lutris, Heroic, overlays | process names that pause the offer |

The Link enforces `enabled`, `hours`, `models`, `concurrency` and idle-only on the machine. The router (OpenVibe.AI)
enforces `audience`, because only it can resolve a requester's followers or group. Before any traffic, the router runs
canary prompts with known answers and checks the model name the local server reports against the one you declared;
about 1% of answers are re-run on another trusted machine with the same model and compared. A new machine serves the
free tier only until it passes. Failed verification stops traffic to it.

**Idle-only.** While you game, stream or sit at the keyboard, the offer pauses and community requests are refused;
after `quiet_minutes` with no signal it resumes. The plugin reads what each OS offers: NVIDIA/AMD GPU utilization
(`nvidia-smi`/`rocm-smi`), the process list (`ps` or `tasklist`) for the names in `busy_processes`, and keyboard/mouse
idle (`xprintidle` on X11, `HIDIdleTime` on macOS, `GetLastInputInfo` on Windows). A probe that is not available is
never treated as busy.

**Privacy, said plainly.** A community machine sees the prompt. Only requests that allow community capacity are sent
here, and every answer is labelled Community. The Link advertises that sentence (`ai.offer.privacy`) and
openvibe.link/machines shows it when the offer is on.

`status.capabilities.ai` advertises the offer as `ai.offer` (`enabled`, `models`, `hours`, `concurrency`, `price`,
`audience`, `idle_only`, `quiet_minutes`, `open_now`, `paused`, `privacy`, `ready`) and per-model speed as `ai.speed`
(tokens a second, for the seller card) so Bot and Network can list it. It also reports `ai_community_requests`,
`ai_community_tokens_in` and `ai_community_tokens_out` once it has served something. Credits are recorded by the
router as pending until the requester is charged; a volunteer (price 0) earns kudos instead, which never expire and
buy queue priority and a bigger free limit, never cash. Cash payouts are a separate, later switch.

## Three separate things: your use, sharing, the desktop

Using your own models, sharing them with the network and letting an agent use the screen or browser are three
different choices. Turning one on never turns on another. `status.capabilities.ai` reports each one apart, as
`ai.uses`, with a plain sentence (`says`) a screen can show as it is. Describe is sent when the plugin starts and again
only when a model's readiness changes, so it holds only what the configuration fixes; what own use and sharing are doing
now is in every telemetry, as `ai_own` and `ai_sharing`, and `ai.uses.own.states` / `ai.uses.sharing.states` give the sentence for each state:

| key | `on` | states (telemetry) |
|---|---|---|
| `own` | `true` while the plugin is here | `ai_own`: `ready`, `busy` (every slot is answering now), `offline` (no server answered the last check; a request checks again and is refused if none answers, never sent elsewhere) |
| `sharing` | `offer.enabled` only | `ai_sharing`: `off`, `ready`, `closed` (outside its hours), `paused` (the machine is in use), `offline`, `waiting` (a pool) |
| `desktop` | always `false` | `separate` (in describe): this plugin never grants the screen, keyboard, files or browser; the computer plugin has its own permission |

`own.where` says where your prompts may go, from every model server configured for them (the endpoint and every
`extra_endpoints` server, answering or not: a request for a model not known yet reads them again and goes to the one that
lists it; no name lookup) and the `speech` server below when one is set (it reads your finished answers), and the
farthest counts. It is `this machine` (loopback) or `your network` (a private or
link-local address, or a machine pool); a screen must not say "on this machine" unless it says `this machine`. No proxy
is on the way: the model-server transport ignores `http_proxy`/`https_proxy` and refuses redirects, and a public address
is refused before contact (below), so `elsewhere` is only the fallback for an address it cannot read. `own.models` are the models known when the plugin started; `sharing.models` are
only the ones offered (empty while sharing is off). Every state comes from what was observed: a server that answered,
replies running now, the clock and the busy check. Nothing in `ai.uses` is a switch: it changes nothing on the machine.

`own.where` is where the model server is, not a claim that a prompt stays there: a server you run on 127.0.0.1 may
still pass a prompt on (an Ollama cloud model, a gateway). Whether this machine keeps a prompt to itself is `ai.local` alone
([below](#does-the-prompt-stay-here)); a page that says so shows `ai.local.says`, never `own.where`.

## Where your models answer

Once "Let my AI use this computer's models" is on for the machine, on openvibe.link/machines:

- **OpenVibe.Chat.** Under "Your AI key" in your settings, choose "A model on my own computer". The machine card's
  "Use these models in OpenVibe.Chat" fills it in. Your Vibe (tick "Vibe thinks with it too") and the AI members you
  set up in rooms then think with it.
- **OpenVibe.Live.** A streamer's AI chat viewers: Dashboard, Chat AI, AI Chat Viewers, Key & Budget, AI source "A
  model on my own computer (free)".
- **Any of your computers.** Choose "any" instead of one machine. OpenVibe asks the fastest of yours that is on and
  has the model (by `ai_tokens_per_s`), then the next when one is busy. It is never anyone else's machine.
- **Your own code.** `openvibe-sdk/bot`: `bot.machines.chat(id, { model, messages })` asks one of the machine's
  models as you (SDK 0.67.0).

When the machine is off or its model server is down, the request fails and says so. Nothing else answers in its place.

## Does the prompt stay here?

No page may claim that your machine keeps a prompt to itself until a privacy review has confirmed it (plan card 15
AW-03). The plugin reports what is confirmed in `describe` as `ai.local`, and a page shows its `says` sentence,
nothing stronger:

| key | meaning |
|---|---|
| `confirmed` | `true` only when every model offered now is confirmed |
| `models` | the confirmed models |
| `not_confirmed` | `{model: why}`: `no_review`, `review_not_current`, `own_server`, `pool`, `proxy`, `not_loopback`, `not_ready` |
| `review` | `none`, `current` or `not_current` |
| `says` | the sentence to show |

A review can cover only a model the plugin runs itself (`serve`): the pinned llama.cpp build on 127.0.0.1 and a model
file checked against its sha256. It is recorded in `plugins/ai/openvibe_ai/privacy.py` (`REVIEW`) with the plugin version
and llama.cpp build it reviewed; another version or build is `not_current`. These are never confirmed:

- **A model server you run** (Ollama, LM Studio, a gateway), even on 127.0.0.1. It may pass a prompt on: Ollama's cloud
  models answer on ollama.com, and a gateway forwards to a hosted API. The plugin cannot see past it.
- **A pool.** The head answers, and the work is shared with the other machines.
- **A proxy** that would carry the request. The plugin's own inference transport uses no proxy (`http_proxy` is
  ignored, [below](#the-command)), so this applies only to another transport, such as one a test injects.

No review is recorded yet, so today `ai.local.confirmed` is `false` on every machine. A Link from before this (no
`ai.local`) confirms nothing either. While a served model restarts, its requests fail; they never go to another server.

`ai.local` follows the model as it starts and stops. The first describe is made before setup starts a served model, so
it says "No model answers on this machine now"; within a second of the model answering, the plugin describes itself
again and Link sends a status with the new `ai.models`, `ai.ready` and `ai.local`. When the model stops, the next
status takes back what it said, a confirmation too. Anything the plugin cannot read about this counts as changed.

## The command

`ai` `{"model", "messages": [{"role": "system"|"user"|"assistant", "content"}], "max_tokens"?, "temperature"?}` →
`{model, message: {role: "assistant", content}, usage?, finish_reason?, ms}`.

- At most 200 messages of 64 KB each. A model the machine does not offer is refused (`bad_value`), and so is a request
  while another runs (`not_ready`).
- When no model server answers, the command is `not_ready` and `describe` says `ai.ready: false`.
- Its telemetry (Link v0.29.0) says whether a model is answering now (`ai_busy`), and what own use and sharing are doing
  now (`ai_own`, `ai_sharing`, the states of `ai.uses` above). Once one has answered, it also gives
  how fast the last model answered here (`ai_model`, `ai_tokens_per_s`): the reply's tokens over the whole answer's
  time, averaged with the earlier answers, the latest counting most. openvibe.link/machines shows it beside the models.
  Only a current measurement is shown (ai plugin, AW-03): a speed goes after 15 minutes without a new answer, when its
  model is no longer offered, when the model server stops answering or an answer fails, and when another server now
  answers the model (a new server's first answer is its own speed, never averaged with the old one's). An answer that
  started before the server or the offered models changed is not counted, and answers count in the order they began:
  a reply or a failure of one that began before the last counted answer or failure changes nothing. With no current
  speed, nothing is shown; the core and Bot take each telemetry frame whole, so a speed left out is gone there too.
  When the ai plugin's process exits or restarts, the core stops sending its last frame (and sends empty frames if
  nothing else is left), so Bot's machines list and OpenVibe.AI's ranking do not keep a speed from a process that is
  gone ([protocol](protocol.md)).
- It never acts on the machine, so it also runs while the machine's stop is latched.

**Embeddings (v0.82.0, contracts 0.448.0).** `ai` `{"model", "input": ["text", …]}` → `{model, embeddings: [[number]],
usage?, ms}`: one vector per text, in the order given, from the model server's OpenAI-compatible `/v1/embeddings`
(Ollama, llama.cpp's server with `--embedding`, LM Studio). 1 to 64 texts of at most 8192 characters; values are
rounded to 6 places, and vectors too large for one answer (over 450 KB) are refused with "send fewer texts". `describe`
says `ai.embed: true`. OpenVibe.AI uses it to run embeddings on the shared node instead of production.

**Images and a second server (ai plugin 0.6.0, plan 3.3b).** An input item may also be `{"text": …}` or
`{"image": base64}` (a data URL is fine; at most 2 MB, 8 images per request) for a model that embeds images, such as CLIP.
`extra_endpoints` (at most 4 bases) names more OpenAI-compatible servers on the machine, each answering the models it
lists: Vision's CLIP server (`npm run clip-server` in OpenVibe.Vision, `http://127.0.0.1:7997`) beside Ollama gives
`clip-vit-b-32`, and its requests go to it even while Ollama is down. Both `endpoint` and `extra_endpoints` must be on
this machine's own network (loopback, private or link-local); a public address is refused before contact, never tried
as an external fallback. Discovery, chat and embeddings never follow a redirect or proxy off an approved local server
(a redirect is refused) while model/build downloads keep their separate provisioning transport. The whole config is
validated before any setting or readiness changes, so a refused config leaves the accepted one in place. Turning on an
own model never turns on the network offer, and the desktop/browser plugins have separate controls and permissions.

**Read-aloud in your own voice (ai plugin 0.7.0, bot.command@1 1.2.0).** When you choose your own machine's voice
for read-aloud, the words of one finished answer can be read by a speech server on this machine instead of OpenVibe's.
It is off until you set it up, in the plugin's config:

```json
{ "speech": { "endpoint": "http://127.0.0.1:8880", "voices": ["af_heart", "bm_george"] } }
```

| key | default | meaning |
|---|---|---|
| `endpoint` | none (needed) | the speech server's OpenAI-compatible base (`/v1/audio/speech`), such as Kokoro-FastAPI, or Piper behind one; loopback, private or link-local only |
| `voices` | none (needed) | the voices you offer, 1 to 64 ids the server has |
| `model` | `kokoro` | the model name the server is asked for |
| `format` | `mp3` | `mp3`, `wav` or `opus` (sent as `audio/mpeg`, `audio/wav`, `audio/ogg`) |
| `timeout_s` | `60` | how long one reading may take (5 to 300) |

`describe` then says `ai.speech: true`, lists `ai.voices`, and adds the speech model to `ai.models`. The speech model
is never offered to the network, and a chat or embedding for it is refused. The speech server counts in
`ai.uses.own.where`, so a speech server on another machine of your network makes it `your network`. In `ai.local` the
speech model is never confirmed (`own_server`, like any server you run), so `ai.local.confirmed` is `false` while
read-aloud is set up.

`ai` `{"model", "input": text, "voice", "speed"?}` → `{model, voice, mime_type, audio}` (base64).

- Only for the machine's owner: a request Bot does not name as from the owner, and any community request, is refused
  (`not_allowed`).
- 1 to 1000 characters; `speed` 0.5 to 2 (1 when missing); a voice or model the machine does not list is refused
  (`bad_value`). Any other field is refused too, so the volume, which stays in the browser, is never sent.
- It shares the model's slots: while another request runs it is `not_ready`, never queued.
- More than 360 KB of sound is refused ("send fewer words"), because the answer must fit in the core's 512 KB. A
  server that fails, or gives no sound, fails the reading and says why. It never answers with an empty reading.
- If you turn read-aloud off or change it while a reading is being made, that reading is not sent.
- The machine keeps neither the words nor the sound, listens to nothing, and plays nothing itself.

## Machine pools (Linux)

Several of your machines on the same local network can serve one model together, as one offer: a gaming PC and a
laptop, or a few servers in one rack (the pooled machines design, 2026-11-06). The engine is llama.cpp's RPC backend:
`rpc-server` on every member and `llama-server --rpc` on the head, which sees the prompt and answers; the members
lend their memory and only receive tensors. It runs on any GPU llama.cpp supports, and on the CPU. Pools across the
internet, and pools of machines that are not all yours, are not possible.

llama.cpp's RPC has no authentication of its own, so the plugin never exposes it:

- **The engines run in their own network namespace** (an unprivileged Linux user and network namespace with only
  loopback). `rpc-server` and `llama-server` cannot be reached from the local network or from the host's own
  loopback; a private Unix socket (mode 0600) is their only way in or out. The worker refuses to start on the host's
  network, and it dies with the plugin.
- **The private link** is the only door to a member's `rpc-server`: TLS 1.3 on the member's private address (an RFC
  1918 address configured on one of its interfaces; never 0.0.0.0, loopback or a public address), with mutual
  certificate pinning. A member accepts only the pool head's certificate; the head accepts only each member's. Each
  machine makes its own Ed25519 key when the person at it approves the pool; only the public certificate goes to
  Network. The link carries tensors, status, run and pause, and the link probe, nothing else: no machine can run
  anything on another.
- **Leaving drops the link and the key at once**: `pool_cli leave`, the owner's Stop pool on openvibe.network,
  removing a machine, signing it out or pairing it to someone else. Every machine renews its readiness with Network
  every two seconds and sees the change there; the pool needs every machine to approve again.
- **Idle-only and the kill switch hold for the whole pool.** The head asks every member every half second; any member
  that is in use (a game, OBS, the person at the keyboard, another program on the GPU; the pool's own GPU use does not
  count), outside its hours, offline or stopped by its kill switch pauses the whole pool, and a member the head stops
  calling pauses itself after three seconds. The kill switch (an stop of any machine) holds the pool until
  its latch is cleared. Network marks the pool's offer not ready when any machine misses a renewal for ten seconds.
- **You keep working (AW-03).** Between those checks the engine runs below your programs, as a served model does: the
  namespace starts under `nice -n 10`, so `rpc-server`, `llama-server --rpc` and every process they make inherit it,
  and its session group is lowered too. The same limit holds: a nice value counts only inside its CPU group. While
  the engine runs, `ai.pool` carries `nice` (the least lowered of the namespace and everything under it, read from the
  system) and `nice_scope` (`machine` or `cgroup`, as under `serve`); neither key appears while it is paused or when
  it cannot be read. Measured by `plugins/ai/tests/test_pool_attended.py`: a member's real namespace runs a throwaway
  `rpc-server` with 4 busy workers, sharing one core with your own CPU work.

  | Platform | Where | You got, beside one engine worker | Without this change |
  |---|---|---|---|
  | Linux x86_64 (Intel i7-10750H, 12 threads, kernel 7.0), bubblewrap, 2026-12-24 | a test run already at nice 15 beside other work (the engine held at 19), one CPU group for both | 38% of the shared core vs 16% (2.4×) | 20% vs 20% (1.0×) |

  Only the platform above was measured. Under the installed service (a CPU group of its own, `nice_scope: cgroup`) the
  nice does not put the engine below your desktop, as the second row of the `serve` table measured.

### Setting one up

You need Linux on every machine, `bubblewrap` (recommended) or `unshare` and `ip` (util-linux and iproute2), OpenSSL,
and llama.cpp built with `GGML_RPC=ON` (the tested revision is `bcb0152876e8f0b684ba70d3defcab6cdf35adb5`; its RPC
server is `ggml-rpc-server`, `rpc-server` in older releases). Each machine must be paired through OpenVibe.Network.
The engine runs in a private network namespace: bubblewrap is tried first and works on a default Ubuntu 24.04 even
though `kernel.apparmor_restrict_unprivileged_userns=1`; without bubblewrap, `unshare` needs unprivileged user
namespaces allowed (`kernel.apparmor_restrict_unprivileged_userns=0` on Ubuntu 24.04). If neither can make a
namespace, pooling refuses instead of using the host network and says: "Pooling needs an isolated network for the
engine. Install bubblewrap (sudo apt install bubblewrap) and try again."

1. On every machine, give the ai plugin a pool configuration:

   ```json
   {
     "pool_directory": "/home/me/.local/share/openvibe-link/pool",
     "pool_credential_file": "/home/me/.config/openvibe-link/credential.json",
     "pool_address": "192.168.1.2/24",
     "pool_engine": {
       "rpc_binary": "/opt/llama.cpp/bin/ggml-rpc-server",
       "llama_binary": "/opt/llama.cpp/bin/llama-server",
       "model_path": "/models/llama-3.3-70b-instruct-q4_k_m.gguf",
       "context": 4096,
       "model": {"model": "llama-3.3-70b-instruct-q4_k_m", "parameters_b": 70, "memory_mb": 45000}
     },
     "offer": {"enabled": true, "price": {"in_per_million": 0.2, "out_per_million": 0.6}}
   }
   ```

   `pool_address` defaults to the address of the default route; `pool_port` defaults to 50053. `memory_mb` is what the
   model needs, weights and context. Every machine announces itself to Network every minute until it is in a pool
   (or once by hand: `python -m openvibe_ai.pool_cli announce --credential-file … --directory …`).
2. On openvibe.link/machines, "Pool these machines" lists your machines that checked in from the same local network
   (one public address, one private subnet). Choose two to eight; the head defaults to the one with the most free
   VRAM.
3. On **each** machine, approve it:

   ```sh
   python -m openvibe_ai.pool_cli approve --credential-file /home/me/.config/openvibe-link/credential.json \
       --directory /home/me/.local/share/openvibe-link/pool --pool pool_…
   ```

   It shows the owner, the head and the members, says what the head sees, and needs the word `approve`. The key stays
   on the machine; its certificate is valid for 30 days, after which the pool is made again.
4. When every machine has approved, the head measures each link (three round trips under 5 ms; at least 300 Mb/s, or
   1 Gb/s for a model over 30B) and checks the pool's free memory against the model, then starts. The offer appears
   as one offer, labelled "Community pool (N machines)", with one price for the pool. Before choosing a model,
   `pool_cli fit --models models.json [--benchmarks measured.json]` on the head prints the links and what fits; a speed
   is shown only from a dated, sourced measurement on the same hardware, never a guess.

A pool is never edited: another head, member or key is a new pool, approved again on every machine. Leave from any
machine, even offline: `python -m openvibe_ai.pool_cli leave --credential-file … --directory … --pool pool_…` deletes
the key first, then tells Network, which stops the pool for every machine.

### Tests

`plugins/ai/tests/test_pool.py` checks the trust boundary with real TLS and real keys (only the head reaches
`rpc-server`, another member or a stranger is refused, plain connections are refused, no wildcard, loopback or public
listener, the probe refuses a machine off the network), the pool rules on two machines (the head starts only after
every member runs; idle-only on a member or the head pauses everyone; the kill switch stops the pool at once; a
silent head pauses its members; leaving or a revoked membership closes the link and deletes the key; closing keeps
it) and the plugin's stops. `test_pool_linux.py` runs the engines in real namespaces: the worker refuses the host
network, `rpc-server` is reachable only through its private socket, and two machines on a throwaway network pool and
serve through the tunnel with stand-in engines. The pool workflow (`.github/workflows/pool.yml`) builds llama.cpp at
the pinned revision and runs the same two-machine scenario with a real model.
