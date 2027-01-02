# OpenVibe Link

OpenVibe Link connects your computers, phones and robots to OpenVibe.

**Live site:** https://openvibe.link · **API docs:** https://openvibe.services · **For AI:** https://openvibe.link/llms.txt
**Install:** `curl -fsSL https://openvibe.link/install | sh`

One service for your computers, servers, Raspberry Pis, phones and robots: pair it once with OpenVibe and products
like **OpenVibe.Bot** (robots: drive, cameras, sensors, with safety) and **OpenVibe.Actor** (computer control for AI
agents, at the level you set on the machine) can use the device. It connects out, needs no open ports, and keeps a local kill switch.

**Sharing, plainly.** Out of the box Link works for you alone. It can also share a machine with other people, and every
way of doing so is off until you set it up on that machine and switch it on (Your machines on
[openvibe.link](https://openvibe.link/), For other people):
- **Other people's coding tasks, agents and tools** run in a locked box of their own (a separate user, its own files):
  never your files, sign-ins or keys; tasks and agents reach the public internet through your connection, tools get no
  network ([docs/worker.md](docs/worker.md)).
- **Lent browsers and desktops** run sandboxed with the public internet only, never your home network; their visits go
  out through your internet connection, so the sites they open see your address ([docs/computer.md](docs/computer.md)).
- **Your AI models** answer only people who chose community computers, only while the machine is idle (by default), and
  each answer is labelled Community; the machine sees their prompts and nothing of yours ([docs/ai.md](docs/ai.md)).
Visiting an OpenVibe site never needs Link: a web page installs nothing and never uses your computer for anyone else.
More in plain words: [How OpenVibe works](https://openvibe.network/how-it-works).

Every release is built by CI for every system: **Windows x64 and ARM64**, **macOS Apple silicon and Intel**, **Linux
x64 and ARM64** (`.deb`, `.rpm`, a tarball, and the `curl | sh` script), and the **Android APK**. The
[openvibe.link install page](https://openvibe.link/#install) picks the visitor's OS and offers the others; the
[install guide](docs/install.md) has the exact steps, including the home-screen web app for iPhone and iPad.

On a robot's Raspberry Pi (or other Linux computer), the one command:

```sh
curl -fsSL https://openvibe.link/install | sh
```


It turns on I2C and SPI, installs the camera tools, finds the kit (an Adeept ADR036 4WD, a ROS 2 robot), shows a code
to approve at openvibe.bot/link, and pairs: the robot is made, drivable on its panel and, if you chose it, live on your
OpenVibe.Live channel ([docs/install.md](docs/install.md#the-one-command-raspberry-pi-and-other-linux-robots)).

With a robot already added on openvibe.bot:

```sh
curl -fsSL https://openvibe.link/install | sh -s -- --robot rob_… --code ABCD-1234 --driver adeept
```

openvibe.bot shows this command with the robot's id and a fresh code. `--driver` is `adeept`, `adeept-mecanum`, `cozmo`, `ros2`,
`looi` (the community's Generic LOOI driver, [docs/hardware-looi.md](docs/hardware-looi.md)) or `none` (dry run; the old `--robot adeept` form still works but is deprecated). A robot paired through
OpenVibe.Network gets `--network <URL> --pairing pair_… --code ABCD-1234` instead of `--robot`. Details, manual
install, Windows and configuration: [docs/install.md](docs/install.md).

**Upright and square places from your own machine (off by default).** With `OPENVIBE_LINK_SHAPES=on` in Link's
environment, a place OpenRestream wants upright or square (TikTok, Shorts, Reels) is made here: cut where you placed it,
or whole over blurred sides, one encode for all the places with the same shape. A short test encode first says plainly
when this machine is too slow for it; that place is then not sent, and the others go on ([docs/restream.md](docs/restream.md#a-places-shape)).

**The Adeept camera glides and holds still (v0.88).** Its plugin (0.3.0) turns the pan/tilt servos at most 60 degrees a
second (`servo_speed_dps`; 0 moves at once), so a command for a far position glides there instead of swinging the head
across at the servo's full speed, and a stop leaves it where it is. Steering no longer re-sets the PCA9685's frequency
before each motor update (`reassert_frequency`, now off): that put the chip to sleep for a moment and the camera servos on
it twitched whenever someone steered, even with the wheels locked. Its telemetry says where the head is pointed (`sensors.look`), so
every viewer's look pad on openvibe.bot starts from the camera's real place.

**A hung camera comes back by itself (v0.87).** A camera program (rpicam-vid, or `video.command`) that writes
nothing for 8 seconds is stopped and started again, under OpenRestream's 20-second media-stall end, so a stuck sensor
no longer leaves the stream frozen until someone restarts Link. Desk streams, which may be quiet on purpose, are left
alone.

**The Adeept robot will not ram a wall (v0.86).** Its plugin (0.2.0) reads the ultrasonic distance on every drive
command while the head looks ahead: forward motion slows from 30 cm and stops at 12 cm; backing away, turning and sliding
are never limited, and a head turned or tilted away from its centre (the sensor is on it) leaves the drive alone. Set
`front_guard` in the plugin's config to tune or switch it off.

**A Raspberry Pi's buzzer and distance sensor work (v0.85).** lgpio (under gpiozero on a Pi 5 and Raspberry Pi OS
trixie) makes its notification pipes in its working folder, and a plugin ran where nothing is writable, so gpiozero fell
back to a pin factory with no hardware PWM and no edge timing: the Adeept robot came up `faults: buzzer, ultrasonic`.
Each plugin now gets its own writable folder as `LG_WD` (unless its environment sets one).

**A failed job says why (v0.84).** A job the Link could not run (no runtime, a sandbox that would not start, an input
that would not fetch) ends `failed` with `detail`: the reason in plain words, so the person who asked is told (Bot
keeps it, Run passes it on as the job's error, Codes shows it) instead of seeing their task move on silently.

**Inputs without a Media key (v0.83).** A job's inputs that are public or unlisted OpenVibe.Media objects (a
`script_run` package bundle: public npm code) are fetched from `https://openvibe.media/o/<id>` with no credential and
checked against their pinned sha256, so any Link runs them; with `worker.media` on, the Link's own app is tried first.
A private input still needs `worker.media`, and `worker.media.no_public_inputs` keeps the old refusal.

**Embeddings on your own model server (v0.82).** The ai plugin also answers `{"model", "input": [texts]}` with one vector
per text from the machine's `/v1/embeddings`, so OpenVibe's search embeddings run on the shared node instead of the
production host. Details: [docs/ai.md](docs/ai.md#the-command).

**Programs with their packages, and runners that keep old jobs working (v0.81).** The skill runner (1.2.0) runs inline
code with an npm packages bundle beside it: OpenVibe.Actor's `script_run` sends a program, its input and a pinned
`node_modules` bundle, and the job still has no network. A machine's declared function now also takes jobs that name an
earlier minor of its major, so updating a runner never strands the requesters that still name the version before.
Details: [docs/worker.md](docs/worker.md#skills-that-run-code-openvibe-skill-runner120).

**A preview of what you built (v0.80).** `openvibe-link preview <dir> [--for 2h] [--detach]` puts a built folder at a
short-lived address only you can open, signed in to OpenVibe: `https://p<6>--<this computer>.openvibe.link`, for 5 minutes
to a day (2 hours by default). It serves the folder read-only, with no listing, no hidden files and nothing outside it.
`--detach` keeps it up in the background and returns with the address, for scripts and agents. A room's check on
OpenVibe opens it as you, read only. Details: [docs/connect.md](docs/connect.md#a-preview-of-a-built-folder).

**An update keeps what the machine is (v0.79.1).** Running the installer again with no flags keeps the account the
service runs as. That matters for a job worker or a desk host set up before v0.78, which runs as root, and for a
computer, which runs as its owner. The update also brings the computer and ai plugins the machine already runs up to
the release. Such a machine can now update with a plain run, which also turns its automatic updates on.

**Design's eyes, and models of its own (v0.79).**
- **A page as a phone and a desktop draw it.** The browser's new `page_check` draws a page at 390 and 1280 px, dark and
  light. For each view it answers what sticks out sideways, targets under 44 px on a phone, text under 12 px, native
  controls and pictures without alt, with a picture of each. OpenVibe's Design bot uses it to check what it and other
  agents build (Actor's `computer_page_check`), and Vision's review panel judges the pictures.
- **Models it runs itself.** The ai plugin's `serve` list runs models here, in llama.cpp, downloaded and checked
  against their sha256, on loopback only (docs/ai.md, "Run the models here"). The shared node and your own computer
  answer OpenVibe's small models instead of OpenVibe's server.

**It keeps itself current (v0.78).** On Linux, a timer looks for a new release every six hours. When there is one and
nothing is running (no job, no live screen, no desk stream), it verifies the release installer, binary, plugin
bundle, and any advertised desk helper before stopping Link. Both timers and manual release upgrades use the same
recovery lock. A release upgrade keeps the existing pairing, role configuration, service unit, and Stop latch;
it does not re-provision this machine. An interrupted upgrade keeps its backup until the expected service answers.
`--no-auto-update` blocks new automatic updates but still allows recorded recovery. A manual upgrade does not clear
that preference. Explicit provisioning flags configure the machine in a separate, serialized installer operation.

**Put a port on the web** with [OpenVibe Connect](https://connect.openvibe.website): `openvibe-link share 8790`
serves the share this computer was picked for at `https://<name>--<you>.openvibe.website` behind OpenVibe sign-in (or
`openvibe-link share --key ovc_… --port 8790` with a key), and `openvibe-link share add` keeps it up with the service;
`openvibe-link status` lists each share ([docs/connect.md](docs/connect.md)).

**Host a shared party computer** with `openvibe-link party host <party-id>` from [openvibe.party](https://openvibe.party). Link shows the running desktop and its Stop action in its window ([guide](docs/party-desktop.md)).

**Ask another machine for access:** `openvibe-link access request <machine> --scope screen,desk --for 1h`. The target owner approves on their machine; a signed, scoped grant controls each use. Turn on **Let my agents talk** to register local agent CLIs and give them Link's `openvibe-link mcp` tools. [Machine access and agent messages](docs/access-and-agents.md) explains scopes, approval, revocation, the inbox, and MCP setup.

**Preview a private network on your own domain:** `openvibe-link mesh preview --domain home.your-name.net` shows the name and addresses this machine would have there, all marked unverified. It only reads and checks nothing; OpenVibe runs no private network yet ([exploration](docs/private-network.md)).

**Sell a local model** on [OpenVibe.Exchange](https://openvibe.exchange):
`openvibe-link exchange serve --model qwen3:32b --public-url https://gpu.example.com/v1`. It serves the model from the
local OpenAI-compatible server (Ollama by default at `127.0.0.1:11434`), registers the public https address through the
Exchange's endpoint-seller flow with your `OPENVIBE_DEVELOPER_KEY`, and removes the offer when you stop it with Ctrl-C.
The public URL must be reachable by the Exchange and is judged by its egress guard; keep it behind your own tunnel or
reverse proxy. The local listener has no buyer authentication (the Exchange's endpoint flow sends no buyer identity), so
bind it to loopback, which is the default.

```sh
openvibe-link            # guided first run: pair, check the link, report this machine's first job
openvibe-link status     # link, plugins, video, battery, shares, stop latch
openvibe-link stop       # kill switch: stop every motor now and keep it stopped
openvibe-link resume
openvibe-link quit       # end the node cleanly (nothing latched), e.g. from a stream launcher
openvibe-link approvals  # the computer plugin at level ask: what waits; approve <id> / deny <id>
openvibe-link tray       # the same in your notification area, with Approve/Deny notifications (Linux, Windows)
openvibe-link memory scan  # what your coding tools remember: read-only, local, secrets removed
openvibe-link memory upload  # send what they remember to your own memory store, after you say yes
openvibe-link memory sync  # write your profile and rules back into the tools, one marked block per file, opt-in per tool
openvibe-link skills sync  # write the skills and rules you chose at openvibe.codes/skills into each tool, with a dry run and undo
openvibe-link exchange serve --model qwen3:32b --public-url https://gpu.example.com/v1  # sell a local model
```

## What is in here

- **Core** (Go, one static binary per platform): pairing, one outbound WebSocket to `wss://openvibe.bot/device`
  (credential in the `Authorization` header only), heartbeats and a deadman, the safety rules (deadlines, owner limits
  clamped before any driver sees a value, a persisted stop, the local kill switch), the plugin supervisor, WHIP video
  publishing with pion, and the system service (systemd, launchd, Windows).
- **Plugins** (separate processes, JSON lines over stdin/stdout): [`dryrun`](plugins/dryrun), the Adeept 4WD Smart Car
  Kit [`adeept_adr036`](plugins/adeept_adr036/README.md), [`cozmo`](plugins/cozmo/README.md) through PyCozmo, and
  [`relay`](plugins/relay) for existing Live hardware clients, and [`ros2`](plugins/ros2/README.md) for ROS 2 robots
  (`cmd_vel`, battery, scan/range, odometry and camera, as a node with rclpy or through rosbridge). LOOI's driver is the community's
  ([docs/hardware-looi.md](docs/hardware-looi.md) is its contract). Each plugin stops its own actuators when stdin closes,
  at a command's deadline and after 1 s without a heartbeat, so the core dying never leaves motors running.
- **ESP32 library** ([`esp32/`](esp32/README.md), `OpenVibeLink`): the device side of the protocol for ESP32 boards —
  pairing, the control link, drive/actuator commands, telemetry, heartbeat, deadman and stop — but no jobs or video.

**Community robots:** a profile people submit on openvibe.bot (`community.<name>`) is reviewed by an OpenVibe admin
and signed by Bot (Ed25519 over its canonical JSON). `openvibe-link profile verify community.<name>` checks that
signature against the key Bot publishes (`--key-id` pins one) and names the plugin the robots run; pairing with a robot
on a community profile runs the same check and warns when it fails. Install a community plugin only when it passes
([docs/plugins.md](docs/plugins.md#community-plugins)).

**Your computer for your agents:** `--computer observe|ask|trusted|full` adds the `computer` plugin (terminal, files,
screen, mouse and keyboard, and a browser of its own for OpenVibe.Actor), running as your own account, at the level you set on the machine; `ask` waits for
your answer in the tray, a notification's Approve button or `openvibe-link approve <id>` ([docs/computer.md](docs/computer.md)).
With it on, you can also watch the machine's screen live on openvibe.bot. Only you see it, it runs for up to 30
minutes, and `openvibe-link stop` ends it at once ([the live screen](docs/computer.md#the-live-screen-screen_stream-node-v0120)).

**Your own models for your OpenVibe work:** the `ai` plugin lets OpenVibe use a model you already run at home (Ollama,
LM Studio or llama.cpp's server) for your own work, at no cost and with no open port, once you turn on "Let my AI use
this computer's models" on openvibe.link/machines ([docs/ai.md](docs/ai.md)). The installer sets it up with `--ai`.

**A machine that runs your jobs:** add it on openvibe.link/machines, which prints the same installer with `--worker`: the
job worker runs each job as an unprivileged user in a sandbox, and the OpenVibe.Codes job runner lets you start a coding
task on openvibe.codes/run from any browser and have this machine do it ([docs/worker.md](docs/worker.md)). Add
`--plan-logins` to use the coding plans you already signed in for here: it names those login files for your jobs, sets
the service's HOME to your home, and says how to sign in a tool that is not ready, without ever reading or printing a
login's content.

**What the machine does for the network:** the owner sets the machine's roles on openvibe.link/machines
(`codes.worker`, `desks.host`, `ai.host`, `bot.robot`). Link reads them at its check-in, keeps them, and applies
the ones this machine was installed for: the job worker starts if the local configuration has it, and the machine says
plainly which role it could not honour. The local configuration always wins: a role never installs anything and never
turns on a feature you turned off here.

**Link's own window:** the tray's **Open Link** (or `openvibe-link panel`) opens a small page on the machine itself
at `127.0.0.1` that shows what runs here, what this computer allows, your shares, the coding-agent CLIs and the Codes
tasks this machine ran today, and what happened, and lets you pause everything, stop one thing, turn a capability off,
share a port, or send a file, a note or copied text to another of your machines (sealed on this computer with
openvibe-sdk/locker; the other machine lists the sender and size and asks before saving). A transfer is uploaded in
parts, so a dropped connection continues where it stopped; on the same network it is handed over directly, and
otherwise the relay holds only ciphertext. Clipboard sharing is a per-machine switch, off by default and text only;
with auto-accept on, the daemon saves a received file to Downloads and puts received copied text on the clipboard
without needing the window open. It is served only on loopback, with a per-run token in the address fragment that
every API call must send; see [docs/panel.md](docs/panel.md) for the security rules.

**Your machines:** [openvibe.link/machines](https://openvibe.link/machines) opens the signed-in machines hub: each
paired machine, whether it is online, the roles it plays (Codes jobs, desks, your own models, a robot), and pairing a
new one from [openvibe.link/pair](https://openvibe.link/pair). It is the same account page on openvibe.my, reached from
Link's own name.

**Link on your phone (Android, v0):** the same pairing and connection as desktop Link, in an app: your agents'
approvals in your pocket (money, passwords, deletions and a send to a new recipient ask for a fingerprint first), the
Dock's activity read-only, and **Send to OpenVibe** from any app's share sheet to your Download drive. It pairs from
openvibe.bot/link/phone and shows up as a device of kind `phone`. No phone automation at all in this version: no
AccessibilityService, no screen capture. Build, install and the security notes: [docs/android.md](docs/android.md).

**Git on this computer (Git plan G3):** `openvibe-link clone '<link>'` serves a "Clone to my computer" request from
git.openvibe.codes: it shows the repository and the folder, asks you, clones with your own git inside the root you
chose (`--root`, default `~/OpenVibe`), reports progress to the page, and refuses an expired request, a folder
outside the root, or a non-empty folder without a second answer. One clone runs at a time per machine. The page's
`openvibe-link://clone?url=…` deep link is the same request. `openvibe-link git connect '<link>'` publishes the
repositories under `--root` to OpenVibe Git, read-only, until Ctrl-C: the page lists them and browses tree, file and
log through the poll the Link opened. The same poll also carries a **"Clone to <this computer>"** from the repository
page: Link asks on this computer — a desktop prompt with Approve and Deny (a notification on Linux, a dialog on
macOS) and the same question with `y`/`N` in the terminal, whichever answers first — and nothing is written until
you approve (`--yes` answers for a script). Neither command opens a port on this computer; both connect out to Git.

Docs: [protocol](docs/protocol.md) (the wire format with OpenVibe.Bot), [plugins](docs/plugins.md) (the driver
protocol, the bundled drivers, and where Actor's computer-control plugin attaches), [install](docs/install.md),
[panel](docs/panel.md) (Link's own window and its security rules),
[memory](docs/memory.md) (what the coding tools on a machine remember, how Link reads it and how it is uploaded to
your own memory store), [skills](docs/skills.md) (the skills hub: which folders each tool reads, the marked block, the
dry run and the undo).
Decisions: [ADR-043](docs/ADR-043-bot-devices-and-control.md).

## Development

```sh
go vet ./... && go test -race ./...                    # the end-to-end tests run the Python dry-run plugin
pip install pytest pillow numpy
for p in sdk dryrun adeept_adr036 cozmo relay ros2 computer; do python3 -m pytest -q plugins/$p/tests; done
scripts/dist.sh v0.0.0-dev                             # every binary, the plugin bundle and SHA256SUMS in dist/
```

`internal/fakebot` is a fake OpenVibe.Bot (pairing, device WebSocket, WHIP) used by the tests. Licence: AGPL-3.0
([LICENSE](LICENSE)). Security reports: [SECURITY.md](SECURITY.md).
