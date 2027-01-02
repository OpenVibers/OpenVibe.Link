#!/bin/sh
# OpenVibe Link installer.
#
#   curl -fsSL https://openvibe.link/install | sh
#   curl -fsSL https://openvibe.link/install | sh -s -- --robot <rob_…> --code <CODE> [--driver adeept|adeept-mecanum|cozmo|looi|ros2|ros2-holonomic|none]
#   curl -fsSL https://openvibe.link/install | sh -s -- --network <URL> --pairing <pair_…> --code <CODE> [--driver …]
#   curl -fsSL https://openvibe.link/install | sh -s -- --network <URL> --pairing <pair_…> --code <CODE> --worker
#   curl -fsSL https://openvibe.link/install | sh -s -- --network <URL> --pairing <pair_…> --code <CODE> --plan-logins
#   curl -fsSL https://openvibe.link/install | sh -s -- --setup <osk_…>
#
# Detects the OS and CPU, downloads the openvibe-link binary and the plugin bundle (checking their SHA-256), creates
# a Python virtual environment for the plugins, disables the Adeept kit's stock control server if it finds it,
# installs the system service and pairs the device with <CODE>. Run it again to upgrade; the credential is kept.
# openvibe.bot shows one of these lines with the robot id (or the Network pairing) and a fresh code filled in.
#
# With no robot and no code (the first line) it is the one command on the robot's computer: on a Raspberry Pi it turns
# on I2C and SPI, installs the camera tools and what the drivers need, looks at the I2C bus for a kit it knows (an
# Adeept ADR036 4WD at 0x5f) and at the camera, installs, then shows a code and a QR code. Its owner enters the code at
# openvibe.bot/link (signed in), sees what was found and approves it; the robot is made, this machine pairs with it,
# and the installer checks the driver and the camera are running and prints the robot's panel.
#
# With --setup (the last line) it is that same command with the setup key of a card made on openvibe.bot/setup/sd-card:
# the card's first boot runs it with nobody at a screen, so openvibe.bot approves the claim at once for the key's
# owner, with the robot's name, model and the rest chosen when the card files were made. No code is shown or needed.
#
# Options:
#   --robot ROBOT    the rob_… id of the robot to pair with (from openvibe.bot). A driver kind here (adeept, …) is the
#                    old meaning of --robot: still accepted, but deprecated; use --driver.
#   --code CODE      the one-time pairing code (or give it as the first argument).
#   --network URL    pair through OpenVibe.Network at URL (the machine gets a node credential, then Bot binds it).
#   --pairing ID     the pair_… id of that Network pairing; a code given here instead (with no --code) is the code.
#   --name NAME      the device's name on openvibe.bot (default: the hostname).
#   --driver KIND    adeept (ordinary wheels), adeept-mecanum, cozmo (bridge), looi (bridge, Bluetooth), ros2 (a ROS 2
#                    robot through rosbridge), ros2-holonomic (mecanum or omni wheels), none (dry run).
#                    Default: none.
#   --worker         this machine runs its owner's jobs (openvibe.link/machines): the job worker is turned on, jobs run
#                    as the unprivileged user openvibe-job in the worker's sandbox with public egress (the service
#                    runs as root, which run_as and the egress need), and the OpenVibe.Codes job runner is added when
#                    Node.js 20+ is installed system-wide. Linux only. docs/worker.md has the details.
#   --plan-logins    with --worker (implied): name the coding tools' own login files that are already signed in on this
#                    computer (Claude Code, Codex, OpenCode, Command Code, Muse Code) as the worker's plan logins, so a Codes job
#                    uses the plan you signed in for. A tool that is not installed or not signed in is skipped with a
#                    line saying how to sign it in. The installer never reads, copies or prints a login's content, and
#                    sets the Link service's HOME to your home (the logins must sit under it). Linux only.
#                    docs/worker.md has the details.
#   --serve-others   with --worker (implied): the worker runs other people's jobs too (Link v0.65; the owner's "Run other
#                    people's coding tasks and agents" on openvibe.link/machines must be on as well): each in the same
#                    sandbox, the public internet only, never with this computer's plan logins or the keys in its
#                    Codes runner's env. Linux only.
#   --desk-host      this machine hosts desks for its owner's agents (docs/computer.md "Desk hosts"; the Desks plan's
#                    step D5): an old laptop, a mini PC or a spare workstation, no screen or login needed. The
#                    service runs as its own account (openvibe-desk), the installer adds what desks need (Xvfb, a
#                    window manager, D-Bus, xdotool, ImageMagick, Chromium) and sizes them to the machine's memory
#                    (max_desks: one per 2 GiB); each agent task gets a desk of its own. Implies --computer trusted
#                    (for that account's own files only); give another level with --computer.
#   --shared         with --desk-host: the desks serve people other than the machine's owner (a desk host OpenVibe or
#                    a community member runs for others; Desks plan D5). Browser desks only, each one's browser in the
#                    worker's sandbox (its own namespaces and cgroup, as the unprivileged user openvibe-job, 1 GiB and
#                    one core at most, the public internet only), and nothing of the machine itself offered. The
#                    service runs as root, which the sandbox needs; the installer adds Google Chrome's .deb (amd64) or
#                    Debian's Chromium, nftables and iproute2. Linux only.
#   --desktops       with --desk-host --shared: lend whole desktops too, not only browsers (Link v0.65): each one an X
#                    display with a window manager, a browser and a terminal, all inside that desk's own sandbox (2 GiB
#                    and two cores at most by default). The installer adds Xvfb, openbox, xdotool, ImageMagick and xterm.
#   --computer LEVEL this machine's terminal, files and screen for its owner's agents (the computer plugin,
#                    docs/computer.md), at LEVEL observe, ask, trusted or full. The service then runs as YOUR account
#                    (the one that ran sudo), never root, and its folders are your home. Linux only; not with --worker.
#   --ai             this machine's own models for its owner's OpenVibe work (docs/ai.md): adds the ai plugin, which
#                    finds Ollama, LM Studio or llama.cpp's server on this machine and relays its owner's questions to
#                    it, with no port opened. The installer says which one answers. Works with any of the above; on
#                    openvibe.link/machines turn on "Let my AI use this computer's models" for it.
#   --ai-endpoint URL  the model server's http(s) base when it is not on one of the usual ports (implies --ai).
#   --restream       send your streams from this machine (docs/restream.md): installs ffmpeg with this system's package
#                    manager (apt, dnf, pacman, zypper, apk or brew) when it is missing and turns on "Send my streams
#                    from this machine". Without --worker the installer then says only what it did, in a few lines.
#   --no-ffmpeg      with --restream: leave ffmpeg out (Link waits for it and tries again every minute).
#   --no-service     install and pair, but do not install the service.
#   --no-claim       with no robot and no code: install without pairing (no code is asked for on openvibe.bot).
#                    --restream with no code never asks for one either: it says how to add this machine instead.
#   --setup KEY      the osk_… setup key from card files made on openvibe.bot/setup/sd-card (or OPENVIBE_SETUP_KEY):
#                    the claim is approved by the key, with no code to enter. Used on its own.
#   --local DIR      install from DIR (openvibe-link-<os>-<arch>, openvibe-link-plugins.tar.gz and their SHA256SUMS)
#                    instead of downloading.
#   --version TAG    release to download (default: latest).
# Environment:
#   OPENVIBE_LINK_BASE   download base URL (default: GitHub releases of OpenVibers/OpenVibe.Link).
#   OPENVIBE_SERVER      OpenVibe.Bot origin (default https://openvibe.bot).
#
# The Adeept stock-server check can be pointed at plain files for testing (no root, no crontab command):
#   OPENVIBE_INSTALL_STOCK_ONLY=1   run only that check and exit.
#   OPENVIBE_CRONTAB_ROOT=FILE      edit FILE as root's crontab instead of the real one.
#   OPENVIBE_CRONTAB_USER=FILE      edit FILE as the invoking user's crontab instead of the real one.
#   OPENVIBE_RC_LOCAL=FILE          edit FILE as rc.local instead of /etc/rc.local.
# OPENVIBE_INSTALL_PAIR_ARGS_ONLY=1 prints the `openvibe-link pair` arguments the flags make, one per line, and exits.
# OPENVIBE_INSTALL_AI_CONFIG_ONLY=<config.json> adds the --ai plugin entry to that file and exits.
# OPENVIBE_INSTALL_WORKER_CONFIG_ONLY=<config.json> writes the --worker section into that file (OPENVIBE_JOB_UID,
#   OPENVIBE_JOB_GID, OPENVIBE_NODEJS and OPENVIBE_CODES_DIR stand in for the job user and the runner) and exits.
# OPENVIBE_INSTALL_PLAN_LOGINS_DRY_RUN=1 with --plan-logins prints the steps it would take and what it found, and exits.
# OPENVIBE_INSTALL_PLAN_LOGINS_CONFIG_ONLY=<config.json> with --plan-logins writes the found login files into that
#   config's worker.plan_logins and exits (no root, no service).
set -eu

REPO_URL="https://github.com/OpenVibers/OpenVibe.Link"
CODE=""
DRIVER="none"
ROBOT_ID=""
NAME=""
NETWORK=""
PAIRING=""
SERVICE=1
# Link v0.78: the machine keeps itself current (a timer runs the next release's installer with these same flags).
AUTO_UPDATE="${OPENVIBE_LINK_AUTO_UPDATE:-1}"
UPDATE_POLICY="${OPENVIBE_LINK_AUTO_UPDATE:-keep}"
MANAGED="${OPENVIBE_LINK_MANAGED_UPDATE:-0}"
# LINK_MANAGED_RELEASE_V1
LOCAL=""
TAG="latest"
WORKER=0
PLAN_LOGINS=0
SERVE_OTHERS=0
COMPUTER=""
DESK_HOST=0
SHARED=0
DESKTOPS=0
AI=0
AI_ENDPOINT=""
RESTREAM=0
NO_FFMPEG=0
# QUIET=1 (--restream on its own): say prints only warnings, and tell says what a person who only restreams reads.
QUIET=0
KEEP_LOG=0
CLAIM_OK=1
DRIVER_GIVEN=0
SETUP="${OPENVIBE_SETUP_KEY:-}"
# The OpenVibe.Codes release whose `openvibe-codes job` the worker runs (protocol openvibe-codes@1.0.0; v0.5.0 prints job
# lines 1.1: each step's input, output while it runs and result, so the task page on openvibe.codes shows the session;
# and it runs every harness the private portal runs, with the argv and the environment the portal learned. v0.5.1 adds
# the portal's limits and turn-cap continuation, the single continuation, and the Know store's lessons. v0.5.2 adds the
# conductor's turn: the `conductor` job kind, and the `openvibe-codes mcp` server it starts with the person's folder).
# v0.7.0 (2026-11-03) lets a conductor's turn run on Codex or OpenCode with the Codes tools, so the conductor can fall
# back to another agent when Claude Code nears its usage limit; an older runner keeps running Claude Code.
# v0.8.0 (2026-11-13) adds `kind: 'check'` jobs: one GitHub Actions workflow job run with act in host mode, which
# OpenVibe.Run's checks scheduler places on worker nodes (CI on shared nodes).
# v0.8.1 binds act's cache server to the job's own loopback (Link v0.64.0 brings it up).
# v0.12.0 (2026-11-17) adds agent homes (job mode 'home') and Actor hand-offs. Since Link v0.76 the Link keeps the runner
# at the release openvibe.codes names, so this pin is only the floor a new machine starts from: a runner already newer is
# kept (Link v0.78: the self-updater runs this installer on every release, and must never take a runner back).
CODES_VERSION="${OPENVIBE_CODES_VERSION:-v0.12.0}"
CODES_DIR=/opt/openvibe-codes
# The act release a check job runs (nektos/act, MIT): the same pin and sha256 as the Codes runner's harness/check.js.
# It is fetched once here, checked, and named to the runner by OPENVIBE_CODES_ACT_BIN, so a check job does not download
# it again; when it cannot be fetched, each check job fetches and checks it itself.
ACT_VERSION=0.2.97
ACT_SHA256=67b4976a56f33ea7870b798912e738ec44eef38e7578ae7b532f2def1c73a5ad

usage() {
	echo "usage: install.sh [--robot rob_… | --network URL --pairing pair_…] [--code CODE | CODE] [--name NAME]"
	echo "                  [--driver adeept|adeept-mecanum|cozmo|looi|ros2|ros2-holonomic|none] [--worker [--plan-logins] [--serve-others]]"
	echo "                  [--computer observe|ask|trusted|full] [--desk-host [--shared [--desktops]]] [--ai] [--ai-endpoint URL] [--restream [--no-ffmpeg]]"
	echo "                  [--no-service] [--no-claim] [--setup osk_…]"
	echo "                  [--local DIR] [--version TAG] [--no-auto-update]"
	echo "  curl -fsSL https://openvibe.link/install | sh      (finds the kit, then shows a code to approve on openvibe.bot/link)"
	echo "  curl -fsSL https://openvibe.link/install | sh -s -- --robot rob_… --code ABCD-1234 --driver adeept"
	echo "  curl -fsSL https://openvibe.link/install | sh -s -- --network https://openvibe.network --pairing pair_… --code ABCD-1234"
	echo "  curl -fsSL https://openvibe.link/install | sh -s -- --network https://openvibe.network --pairing pair_… --code ABCD-1234 --plan-logins"
}
say() {
	if [ "$QUIET" = 1 ]; then case "$*" in warning:*) ;; *) return 0 ;; esac; fi
	printf '%s\n' "openvibe-link: $*"
}
tell() { printf '%s\n' "openvibe-link: $*"; }
# logged CMD…: runs CMD with what it prints (pip's and setuptools' own warnings, a package manager's) in the
# installer's log, which is kept and named only when something failed.
logged() {
	"$@" >> "$INSTALL_LOG" 2>&1 && return 0
	KEEP_LOG=1
	return 1
}

# installed_service_user: the account the installed Link service runs as ("root" when it names none), or nothing when no
# Link service is installed here. An update with no role flags keeps it (2026-11-17: the shared node, set up before
# v0.78 saved its flags, runs its worker and shared desks as root; a plain update would have made it openvibe-link).
installed_service_user() {
	command -v systemctl >/dev/null 2>&1 || return 0
	[ "$(systemctl show -p LoadState --value openvibe-link.service 2>/dev/null)" = loaded ] || return 0
	u=$(systemctl show -p User --value openvibe-link.service 2>/dev/null)
	printf '%s\n' "${u:-root}"
}

# configured_plugins <config.json>: the names of the plugins that config runs, one a line (nothing without a config). An
# update installs the bundled ones again so they stay current with the Link (2026-11-17: computer kept no page_check and
# ai no serve on a machine updated without --computer or --ai).
configured_plugins() {
	$SUDO test -f "$1" || return 0
	$SUDO python3 -c 'import json, sys
try:
    conf = json.load(open(sys.argv[1]))
except Exception:
    sys.exit(0)
for p in conf.get("plugins") or []:
    name = p.get("name") if isinstance(p, dict) else None
    if isinstance(name, str) and name.isidentifier():
        print(name)' "$1" 2>/dev/null || true
}
die() { printf '%s\n' "openvibe-link: error: $*" >&2; exit 1; }
# ffmpeg_hint <os-release>: the one command that installs ffmpeg on this system, or nothing when there is no single one.
# The same list as Link's InstallCommand (internal/restream/measure.go); a test there holds the two together.
ffmpeg_hint() {
	case "$(uname -s)" in
	Darwin) echo "brew install ffmpeg"; return 0 ;;
	FreeBSD) echo "sudo pkg install ffmpeg"; return 0 ;;
	Linux) ;;
	*) return 0 ;;
	esac
	# shellcheck source=/dev/null
	_ids=$( (. "$1" 2>/dev/null && printf '%s %s' "${ID:-}" "${ID_LIKE:-}") || true)
	for _id in $_ids; do
		case "$_id" in
		debian|ubuntu|raspbian) echo "sudo apt install ffmpeg"; return 0 ;;
		fedora) echo "sudo dnf install ffmpeg-free"; return 0 ;;
		arch) echo "sudo pacman -S ffmpeg"; return 0 ;;
		alpine) echo "sudo apk add ffmpeg"; return 0 ;;
		opensuse) echo "sudo zypper install ffmpeg"; return 0 ;;
		rhel|centos|rocky|almalinux) return 0 ;;
		esac
	done
}
# ffmpeg_get: with --restream, the ffmpeg that is there, or ffmpeg from this system's package manager (it is the
# person's own command, and restreaming needs it), said in one line. A failed install goes on without it: Link waits
# for ffmpeg and tries again every minute. --no-ffmpeg leaves it out.
ffmpeg_get() {
	if _ff="$(command -v ffmpeg 2>/dev/null)"; then tell "ffmpeg: uses the one at $_ff"; return 0; fi
	_hint="$(ffmpeg_hint /etc/os-release)"
	[ -n "$_hint" ] || _hint="get it from https://ffmpeg.org/download.html"
	if [ "$NO_FFMPEG" = 1 ]; then tell "ffmpeg: left out (--no-ffmpeg); restreaming waits for it: $_hint"; return 0; fi
	_pm=""
	for _c in apt-get dnf pacman zypper apk brew; do
		if command -v "$_c" >/dev/null 2>&1; then _pm="$_c"; break; fi
	done
	case "$_pm" in
	apt-get) set -- $SUDO env DEBIAN_FRONTEND=noninteractive apt-get install -y -q ffmpeg ;;
	dnf) set -- $SUDO dnf install -y -q ffmpeg-free ;;
	pacman) set -- $SUDO pacman -S --noconfirm --needed ffmpeg ;;
	zypper) set -- $SUDO zypper --non-interactive install ffmpeg ;;
	apk) set -- $SUDO apk add -q ffmpeg ;;
	brew)
		# Homebrew never runs as root: as the person who ran sudo.
		if [ "$(id -u)" -eq 0 ] && [ -n "${SUDO_USER:-}" ] && [ "$SUDO_USER" != root ]; then set -- sudo -H -u "$SUDO_USER" brew install ffmpeg
		else set -- brew install ffmpeg; fi ;;
	*) tell "ffmpeg: no package manager here that Link knows; restreaming waits for it: $_hint"; return 0 ;;
	esac
	if logged "$@" || { [ "$_pm" = apt-get ] && logged $SUDO apt-get update -q && logged "$@"; }; then
		if command -v ffmpeg >/dev/null 2>&1; then tell "ffmpeg: installed with ${_pm%-get}"; return 0; fi
	fi
	KEEP_LOG=1
	tell "ffmpeg: ${_pm%-get} could not install it, so Link goes on without it and restreams once it is there ($_hint)"
}
# --robot is the rob_… pairing target; it used to name the driver kind, which still works but is deprecated.
robot_arg() {
	case "$1" in
	rob_*) ROBOT_ID="$1" ;;
	*) say "warning: --robot $1 is deprecated; use --driver $1 (--robot now takes the rob_… id from openvibe.bot)"; DRIVER="$1" ;;
	esac
}

# The flags this machine is installed with (Link v0.78), so the updater runs the next release's installer the same way:
# never a pairing code, a setup key, a pinned version or a local folder.
SAVED_ARGS=""
_skip=0
for _a in "$@"; do
	if [ "$_skip" = 1 ]; then _skip=0; continue; fi
	case "$_a" in
	--code|--setup|--pairing|--version|--local) _skip=1; continue ;;
	--code=*|--setup=*|--pairing=*|--version=*|--local=*) continue ;;
	--no-auto-update) continue ;;
	esac
	SAVED_ARGS="$SAVED_ARGS '$(printf '%s' "$_a" | sed "s/'/'\\\\''/g")'"
done

while [ $# -gt 0 ]; do
	case "$1" in
	--no-auto-update) AUTO_UPDATE=0; UPDATE_POLICY=0; shift ;;
	--robot) robot_arg "${2:-}"; shift 2 ;;
	--robot=*) robot_arg "${1#*=}"; shift ;;
	--driver) DRIVER="${2:-}"; DRIVER_GIVEN=1; shift 2 ;;
	--driver=*) DRIVER="${1#*=}"; DRIVER_GIVEN=1; shift ;;
	--code) CODE="${2:-}"; shift 2 ;;
	--code=*) CODE="${1#*=}"; shift ;;
	--name) NAME="${2:-}"; shift 2 ;;
	--name=*) NAME="${1#*=}"; shift ;;
	--network) NETWORK="${2:-}"; shift 2 ;;
	--network=*) NETWORK="${1#*=}"; shift ;;
	--pairing) PAIRING="${2:-}"; shift 2 ;;
	--pairing=*) PAIRING="${1#*=}"; shift ;;
	--worker) WORKER=1; shift ;;
	--plan-logins) PLAN_LOGINS=1; WORKER=1; shift ;;
	--serve-others) SERVE_OTHERS=1; WORKER=1; shift ;;
	--desk-host) DESK_HOST=1; shift ;;
	--shared) SHARED=1; shift ;;
	--desktops) DESKTOPS=1; shift ;;
	--ai) AI=1; shift ;;
	--restream) RESTREAM=1; shift ;;
	--no-ffmpeg) NO_FFMPEG=1; shift ;;
	--ai-endpoint) AI=1; AI_ENDPOINT="${2:-}"; shift 2 ;;
	--ai-endpoint=*) AI=1; AI_ENDPOINT="${1#*=}"; shift ;;
	--computer) COMPUTER="${2:-}"; shift 2 ;;
	--computer=*) COMPUTER="${1#*=}"; shift ;;
	--no-service) SERVICE=0; shift ;;
	--no-claim) CLAIM_OK=0; shift ;;
	--setup) SETUP="${2:-}"; shift 2 ;;
	--setup=*) SETUP="${1#*=}"; shift ;;
	--local) LOCAL="${2:-}"; shift 2 ;;
	--version) TAG="${2:-}"; shift 2 ;;
	-h|--help) usage; exit 0 ;;
	-*) die "unknown option $1" ;;
	*) CODE="$1"; shift ;;
	esac
done

case "$DRIVER" in adeept|adeept-mecanum|cozmo|looi|ros2|ros2-holonomic|none) ;; *) die "--driver must be adeept, adeept-mecanum, cozmo, looi, ros2, ros2-holonomic or none" ;; esac
case "$ROBOT_ID" in ""|rob_*) ;; *) die "--robot must be a rob_… id" ;; esac
case "$AI_ENDPOINT" in ""|http://*|https://*) ;; *) die "--ai-endpoint is the model server's http(s) base, for example http://127.0.0.1:11434" ;; esac
if [ "$SHARED" = 1 ]; then
	[ "$DESK_HOST" = 1 ] || die "--shared goes with --desk-host (a desk host that serves other people)"
	# Nobody sits at a shared desk host to approve, and its desks act on other people's behalf only.
	case "$COMPUTER" in ""|trusted|observe) ;; *) die "a shared desk host runs at level trusted (or observe): nobody is at it to approve" ;; esac
	DESK_HOST=shared
fi
[ "$DESKTOPS" = 0 ] || [ "$SHARED" = 1 ] || die "--desktops goes with --desk-host --shared (desktops lent to other people)"
# What write_computer_config is told a shared host lends: browsers, or browsers and desktops.
DESK_LENDS="$DESK_HOST"
[ "$DESKTOPS" = 0 ] || DESK_LENDS=shared+desktops
# --pairing takes the pair_… id; with no --code, anything else there is the code itself.
case "$PAIRING" in ""|pair_*) ;; *) [ -z "$CODE" ] || die "--pairing must be a pair_… id"; CODE="$PAIRING"; PAIRING="" ;; esac
if [ -n "$PAIRING" ] && [ -z "$NETWORK" ]; then die "--pairing needs --network, the OpenVibe.Network URL"; fi
if [ -n "$NETWORK" ] && [ -z "$CODE" ]; then
	# The updater runs this with the saved flags, which keep --network and never the one-time code (12-10: every machine
	# paired through Network was refused here and stayed on its old Link). A paired machine keeps its pairing; only a
	# first pairing needs the code.
	if [ -z "$PAIRING" ] && command -v openvibe-link >/dev/null 2>&1 && openvibe-link status --json 2>/dev/null | grep -q '"paired":true'; then
		say "paired already: an update needs no pairing code"
	else
		die "--network needs the pairing code (--code)"
	fi
fi
case "$NETWORK" in ""|https://*|http://localhost*|http://127.0.0.1*) ;; *) die "--network must be an https:// URL" ;; esac
# A card's setup key: the one command below, approved by the key (openvibe.bot/setup/sd-card), so it stands alone.
if [ -n "$SETUP" ]; then
	printf '%s' "$SETUP" | grep -Eq '^osk_[A-Za-z0-9_-]{43}$' || die "--setup takes the osk_… key from your card files (openvibe.bot/setup/sd-card)"
	[ -z "$CODE$ROBOT_ID$NETWORK$PAIRING" ] || die "--setup is used on its own (no --robot, --code, --network or --pairing)"
	if [ "$CLAIM_OK" = 0 ] || [ "$WORKER" = 1 ] || [ -n "$COMPUTER" ] || [ "$DESK_HOST" != 0 ] || [ "$AI" = 1 ]; then die "--setup cannot be used with --no-claim, --worker/--plan-logins, --computer, --desk-host or --ai"; fi
fi
# No robot, no code, no Network pairing, not a worker, a computer, a model machine or a restreaming one: the one command
# (openvibe.bot/link, see the top). --restream with no code is a machine that sends streams, not a robot to approve on
# openvibe.bot/link (2027-01-01: it showed a robot's code); the pair step says how to add it instead.
CLAIM=0
if [ "$CLAIM_OK" = 1 ] && [ -z "$CODE$ROBOT_ID$NETWORK$PAIRING" ] && [ "$WORKER" = 0 ] && [ -z "$COMPUTER" ] && [ "$AI" = 0 ] &&
	[ "$RESTREAM" = 0 ]; then CLAIM=1; fi
# --restream on its own (no worker, robot, computer, desk host or models): a person who only restreams reads what is
# installed, paired as what, restreaming on or what it waits for, how to stop and how to remove, and nothing else.
if [ "$RESTREAM" = 1 ] && [ "$WORKER" = 0 ] && [ "$CLAIM" = 0 ] && [ -z "$COMPUTER" ] && [ "$DESK_HOST" = 0 ] && [ "$AI" = 0 ] && [ "$DRIVER" = none ]; then
	QUIET=1
fi

# Run "$@" pair … with the pairing the flags gave: through Network with --network, else Bot's legacy code.
pair_with() {
	set -- "$@" pair "$CODE"
	if [ -n "$NETWORK" ]; then
		set -- "$@" --network "$NETWORK"
		[ -z "$PAIRING" ] || set -- "$@" --pairing "$PAIRING"
	else
		[ -z "$ROBOT_ID" ] || set -- "$@" --robot "$ROBOT_ID"
	fi
	[ -z "$NAME" ] || set -- "$@" --name "$NAME"
	"$@"
}

# plan_logins_home: set PLAN_HOME to the home whose coding-tool login files --plan-logins names. That is the person's
# own home, never root's: run the installer as yourself (it asks for sudo itself), or with sudo from that account.
# The login files must sit under the Link user's home; --plan-logins sets the service's HOME to this one.
plan_logins_home() {
	if [ "$(id -u)" -eq 0 ]; then
		_user="${SUDO_USER:-}"
		case "$_user" in ""|root) die "--plan-logins must be run as the person whose logins they are: run it as yourself (it asks for sudo itself), or with sudo from that account" ;; esac
		_home=""
		if command -v getent >/dev/null 2>&1; then _home="$(getent passwd "$_user" | cut -d: -f6)"; fi
		[ -n "$_home" ] || _home="$(awk -F: -v u="$_user" '$1 == u { print $6 }' /etc/passwd 2>/dev/null)"
	else
		_home="${HOME:-}"
		if [ -z "$_home" ] && command -v getent >/dev/null 2>&1; then _home="$(getent passwd "$(id -un)" | cut -d: -f6)"; fi
	fi
	case "$_home" in */) _home="${_home%/}" ;; esac
	if [ -z "$_home" ] || [ ! -d "$_home" ] || [ "$_home" = / ]; then
		die "no home folder to look for the coding tools' logins (--plan-logins)"
	fi
	case "$_home" in /*) ;; *) die "the home folder must be an absolute path (--plan-logins)" ;; esac
	PLAN_HOME="$_home"
}

# plan_logins_scan <home> <paths-file>: look at each coding tool's own login file (its presence and kind only, never its
# content), say what a job would get, and write each file that is ready to <paths-file>. A tool that is not signed in,
# and a symlink or empty file, are skipped with a line saying how to sign in with the tool itself; a login file whose
# CLI is not on this PATH is still named, with a line to install the CLI system-wide.
plan_logins_scan() {
	_home="$1" _paths="$2"
	: > "$_paths"
	while IFS='|' read -r _id _bin _rel _hint; do
		_file="$_home/$_rel"
		_installed=0
		command -v "$_bin" >/dev/null 2>&1 && _installed=1
		if [ ! -f "$_file" ] || [ -L "$_file" ] || [ ! -s "$_file" ]; then
			if [ "$_installed" = 0 ]; then
				say "  $_id: not installed: skipped (install it and sign in with \`$_hint\`, then run this installer again with --plan-logins)"
			else
				say "  $_id: installed but not signed in: skipped (run \`$_hint\`, then run this installer again with --plan-logins)"
			fi
		elif [ "$_installed" = 0 ]; then
			printf '%s\n' "$_file" >> "$_paths"
			say "  $_id: signed in (~/${_rel}) but $_bin is not on the job runner's PATH: named; install it system-wide so a job can run it"
		else
			printf '%s\n' "$_file" >> "$_paths"
			say "  $_id: signed in (~/${_rel}): named for your jobs"
		fi
	done <<'EOF'
claude-code|claude|.claude/.credentials.json|claude
codex|codex|.codex/auth.json|codex login
opencode|opencode|.local/share/opencode/auth.json|opencode auth login
command-code|cmd|.commandcode/auth.json|cmd login
muse|muse|.config/muse/auth.json|muse login
EOF
}

# plan_logins_steps <home> <paths-file>: the dry run. Lists every step --plan-logins takes and what it finds, without
# writing a config, touching the service or reading a login's content.
plan_logins_steps() {
	_home="$1" _paths="$2"
	say "plan logins (dry run): what --plan-logins will do"
	say "  1. pair this computer for its owner's OpenVibe.Codes jobs (the code from openvibe.codes → Machines)"
	say "  2. set the openvibe-link service's HOME to $_home (the login files must sit under the Link user's home)"
	say "  3. name the coding tools' own login files for the job runner (their content is never read, copied or printed):"
	plan_logins_scan "$_home" "$_paths"
	say "  4. write the names into config.json's worker.plan_logins and restart openvibe-link"
}

# write_plan_logins <config.json> <paths-file>: add the ready login files to worker.plan_logins, keeping the ones the
# owner named before (a tool that is signed out today is skipped at job time, not dropped from the config).
write_plan_logins() {
	${SUDO:-} python3 - "$@" <<'PY'
import json, os, sys
path, names_file = sys.argv[1], sys.argv[2]
try:
    with open(path) as f:
        conf = json.load(f)
except FileNotFoundError:
    conf = {}
worker = conf.get('worker') or {}
named = set(worker.get('plan_logins') or [])
with open(names_file) as f:
    named.update(line.rstrip('\n') for line in f if line.strip())
worker['plan_logins'] = sorted(named)
conf['worker'] = worker
old = os.umask(0o077)
with open(path + '.tmp', 'w') as f:
    json.dump(conf, f, indent=2)
    f.write('\n')
os.umask(old)
os.replace(path + '.tmp', path)
PY
}

# plan_logins_service_home <home>: make the Link service start with the owner's HOME. The worker runs as root, and the
# plan logins must sit under the Link user's home; without this the service's home is root's and the config is refused.
plan_logins_service_home() {
	_home="$1"
	if [ "$SERVICE" = 0 ]; then
		say "plan logins: no service to set HOME on; run the Link with HOME=$_home so it finds the login files"
		return 0
	fi
	if ! command -v systemctl >/dev/null 2>&1; then
		say "warning: systemctl is not here: start openvibe-link with HOME=$_home so it finds the plan logins"
		return 0
	fi
	$SUDO mkdir -p /etc/systemd/system/openvibe-link.service.d
	$SUDO sh -c "cat > /etc/systemd/system/openvibe-link.service.d/home.conf" <<EOF
# Plan logins are files under the Link user's home (install.sh --plan-logins).
[Service]
Environment="HOME=$_home"
EOF
	$SUDO systemctl daemon-reload || say "warning: could not reload systemd; the service keeps root's HOME until it restarts"
}

if [ "$PLAN_LOGINS" = 1 ]; then
	[ "$(uname -s)" = Linux ] || die "--plan-logins is for Linux (the worker's sandbox is Linux only)"
	plan_logins_home
fi

# Test hook: list what --plan-logins would do, without writing a config, touching the service or reading a login file.
if [ "${OPENVIBE_INSTALL_PLAN_LOGINS_DRY_RUN:-0}" = 1 ]; then
	[ "$PLAN_LOGINS" = 1 ] || die "OPENVIBE_INSTALL_PLAN_LOGINS_DRY_RUN needs --plan-logins"
	_tmp="$(mktemp -d)"
	trap 'rm -rf "$_tmp"' EXIT
	plan_logins_steps "$PLAN_HOME" "$_tmp/paths"
	exit 0
fi

if [ "${OPENVIBE_INSTALL_PAIR_ARGS_ONLY:-0}" = 1 ]; then
	pair_with printf '%s\n'
	exit 0
fi

# set_driver_config <config.json>: $PLUGINS, $KIND and $VIDEO (driver_setup's) in that config, the rest kept (a computer
# or ai plugin too). The one command writes the driver the bus suggested, then the one its owner chose, if that differs.
set_driver_config() {
	${SUDO:-} env OV_PLUGINS="$PLUGINS" OV_KIND="$KIND" OV_VIDEO="{$VIDEO}" python3 - "$1" <<'PY'
import json, os, sys
path = sys.argv[1]
try:
    with open(path) as f:
        conf = json.load(f)
except (OSError, ValueError):
    conf = {}
keep = [p for p in conf.get('plugins') or [] if p.get('name') in ('computer', 'ai')]
conf['plugins'] = json.loads(os.environ['OV_PLUGINS']) + keep
conf['device_kind'] = os.environ['OV_KIND']
conf['video'] = {**(conf.get('video') or {}), **json.loads(os.environ['OV_VIDEO'])}
os.umask(0o077)
with open(path + '.tmp', 'w') as f:
    json.dump(conf, f, indent=2)
    f.write('\n')
os.replace(path + '.tmp', path)
PY
}

# claim_robot: ask openvibe.bot for a code, show it (and a QR), and wait up to 16 minutes for its owner to approve it
# on openvibe.bot/link. Approved, it sets ROBOT_ID, CODE (or NETWORK and PAIRING), CLAIM_DRIVER, ROBOT_NAME, PANEL_URL
# and LIVE from the answer, each checked before the shell reads it. Denied or late, it fails.
claim_robot() {
	_answer="$TMP/claim.env"
	# shellcheck disable=SC1091 # the OS's own file, read for its name only
	OV_HW_MODEL="$({ tr -d '\0' < /proc/device-tree/model; } 2>/dev/null || true)" \
	OV_HW_OS="$( (. /etc/os-release 2>/dev/null && printf '%s' "${PRETTY_NAME:-}") || true)" \
	OV_HW_ARCH="$(uname -m)" OV_HW_KIT="${KIT:-}" OV_HW_KIT_NAME="${KIT_NAME:-}" OV_HW_FOUND="${FOUND:-}" OV_HW_CAMERA="${CAMERA:-}" \
	OV_SETUP_KEY="${SETUP:-}" \
	python3 - "${OPENVIBE_SERVER:-https://openvibe.bot}" "$_answer" "${NAME:-$(hostname)}" <<'PY' || return 1
import json, os, re, subprocess, sys, time, urllib.error, urllib.request
server, out, host = sys.argv[1].rstrip('/'), sys.argv[2], sys.argv[3]
hw = {k: os.environ.get('OV_HW_' + k.upper(), '').strip() for k in ('model', 'os', 'arch', 'kit', 'kit_name', 'camera')}
hw = {k: v for k, v in hw.items() if v}
found = [x for x in os.environ.get('OV_HW_FOUND', '').split('|') if x]
if found:
    hw['found'] = found
def call(method, path, body=None, headers=None):
    req = urllib.request.Request(server + path, method=method, data=None if body is None else json.dumps(body).encode(),
                                 headers={'Content-Type': 'application/json', 'User-Agent': 'openvibe-link-installer', **(headers or {})})
    with urllib.request.urlopen(req, timeout=20) as r:
        return json.load(r)
def die(msg):
    print(f'\nopenvibe-link: error: {msg}', file=sys.stderr)
    sys.exit(1)
setup_key = os.environ.get('OV_SETUP_KEY', '')
body = {'hostname': host, 'hardware': hw}
if setup_key:
    body['setup_key'] = setup_key
try:
    c = call('POST', '/api/v1/claims', body)
except urllib.error.HTTPError as e:
    # openvibe.bot says why (a used or old setup key, too many tries): show that, not just the status.
    detail = ''
    try:
        j = json.load(e)
        detail = j.get('detail') or j.get('error') or ''
    except Exception:  # noqa: BLE001 - no JSON body: the status is all there is
        pass
    die(f'{server} refused: {detail}' if detail else f'could not ask {server} for a code: {e}')
except Exception as e:  # noqa: BLE001 - say what happened and stop
    die(f'could not ask {server} for a code: {e}')
if c.get('approved'):
    print("\n  Adding this robot to openvibe.bot with your card's setup key (no code needed).\n")
else:
    print(f"\n  Approve this robot on openvibe.bot (signed in as you):\n    open  {c['verification_url']}\n    code  {c['user_code']}\n")
    try:
        subprocess.run(['qrencode', '-t', 'ANSIUTF8', '-m', '2', c['verification_url_complete']], check=True, timeout=10)
        print('  (or scan this with your phone)\n')
    except Exception:  # noqa: BLE001 - no QR, the link is enough
        print(f"  or open {c['verification_url_complete']}\n")
interval, deadline = max(2, int(c.get('interval') or 3)), time.time() + 16 * 60
sys.stdout.write('  waiting for you to approve it')
sys.stdout.flush()
while time.time() < deadline:
    time.sleep(interval)
    try:
        s = call('GET', '/api/v1/claims/' + c['id'], headers={'X-OV-Claim-Secret': c['secret']})
    except urllib.error.HTTPError as e:
        if e.code == 404:
            die('openvibe.bot no longer knows this code: run the installer again for a new one')
        interval = min(30, interval * 2) if e.code == 429 else interval
        continue
    except Exception:  # noqa: BLE001 - the network blinked: keep waiting
        continue
    state = s.get('state')
    if state == 'pending':
        sys.stdout.write('.')
        sys.stdout.flush()
        continue
    if state == 'denied':
        die('the code was denied on openvibe.bot, so nothing was added')
    if state != 'approved':
        die(f'the code is {state}: run the installer again for a new one')
    p = s.get('pairing') or {}
    network = bool(p.get('pairing_id'))
    vals = {'ROBOT_ID': '' if network else p.get('robot') or '', 'CODE': p.get('code') or '',
            'NETWORK': p.get('network') or '' if network else '', 'PAIRING': p.get('pairing_id') or '',
            'CLAIM_DRIVER': s.get('driver') or 'none', 'ROBOT_NAME': s.get('name') or '', 'PANEL_URL': s.get('panel_url') or '',
            'LIVE': '1' if s.get('live') else '0'}
    shape = {'ROBOT_ID': r'(rob_[0-9A-Za-z]+)?', 'CODE': r'[0-9A-Za-z-]{4,20}', 'NETWORK': r'(https://[A-Za-z0-9.:/-]+)?',
             'PAIRING': r'(pair_[0-9A-Za-z]+)?', 'CLAIM_DRIVER': r'adeept|adeept-mecanum|cozmo|looi|ros2|ros2-holonomic|none',
             'ROBOT_NAME': r"[^'\n\\]{0,80}", 'PANEL_URL': r'((https://|http://(localhost|127\.0\.0\.1)[:/])[A-Za-z0-9.:/_-]*)?', 'LIVE': r'[01]'}
    for k, v in vals.items():
        if not re.fullmatch(shape[k], v):
            die(f'openvibe.bot answered an unexpected {k}')
    with open(out, 'w') as f:
        f.write(''.join(f"{k}='{v}'\n" for k, v in vals.items()))
    print(' approved')
    sys.exit(0)
die('nobody approved the code in 16 minutes: run the installer again for a new one')
PY
	# shellcheck source=/dev/null # written just above, every value checked against its shape
	. "$_answer"
}

# Test hook: ask OPENVIBE_SERVER for a code, wait for the answer, print what pairing would use, and stop.
if [ "${OPENVIBE_INSTALL_CLAIM_ONLY:-0}" = 1 ]; then
	TMP="$(mktemp -d)"
	trap 'rm -rf "$TMP"' EXIT
	claim_robot || exit 1
	printf 'ROBOT_ID=%s\nCODE=%s\nNETWORK=%s\nPAIRING=%s\nCLAIM_DRIVER=%s\nROBOT_NAME=%s\nPANEL_URL=%s\nLIVE=%s\n' \
		"$ROBOT_ID" "$CODE" "$NETWORK" "$PAIRING" "$CLAIM_DRIVER" "$ROBOT_NAME" "$PANEL_URL" "$LIVE"
	exit 0
fi

# write_worker_config <config.json> <job uid> <job gid> [<node.js> <codes dir>]: turn the job worker on in that config
# (kept as it is otherwise, created when missing): jobs as the job user, public egress, caps sized for a coding task,
# and, with a Node.js and a Codes install, the `openvibe-codes@1.0.0` job runner. Keys stay empty for the owner to add.
# write_computer_config <config.json> <level> <home> [desk-host]: add the computer plugin at that level (replacing an
# earlier entry), its folder the owner's home; the rest of the config is kept. A desk host (4th argument 1) keeps its
# desks under <home>/desks, shows no notifications (nobody sits at it) and turns the camera off; a shared one (4th
# argument shared) sandboxes every desk (desk_isolation sandbox) and offers nothing else; shared+desktops lends whole
# desktops too (desk_shared_kinds), each in its own sandbox.
write_computer_config() {
	${SUDO:-} python3 - "$@" <<'PY'
import json, os, sys
path, level, home = sys.argv[1], sys.argv[2], sys.argv[3]
desk_host = len(sys.argv) > 4 and sys.argv[4] in ('1', 'shared', 'shared+desktops')
shared = len(sys.argv) > 4 and sys.argv[4] in ('shared', 'shared+desktops')
desktops = len(sys.argv) > 4 and sys.argv[4] == 'shared+desktops'
with open(path) as f:
    conf = json.load(f)
plugins = [p for p in conf.get('plugins') or [] if p.get('name') not in ('computer', 'dryrun')]
computer = {'level': level, 'roots': [home]}
if desk_host:
    computer.update({'notify': False, 'allow_desk': True, 'desk_dir': os.path.join(home, 'desks'),
                     'browser_profile': os.path.join(home, 'browser')})
    conf['video'] = {'source': 'off'}
if shared:
    previous = next((p.get('config') or {} for p in conf.get('plugins') or [] if p.get('name') == 'computer'), {})
    computer.update({'desk_isolation': 'sandbox', 'desk_egress': 'public', 'allow_exec': False, 'probe': False,
                     'allow_screen_stream': False})
    for k, v in {'desk_memory_mb': 1024, 'desk_cpu_millis': 1000, 'desk_disk_mb': 512, 'desk_pids': 512}.items():
        computer[k] = previous.get(k, v)   # an operator's own sizes are kept on a second run
    # Desktops lent too (--desktops); a second run without it keeps what the host lent before.
    computer['desk_shared_kinds'] = ['browser', 'desktop'] if desktops else previous.get('desk_shared_kinds', ['browser'])
    if 'desktop' in computer['desk_shared_kinds']:
        for k, v in {'desk_desktop_memory_mb': 2048, 'desk_desktop_cpu_millis': 2000, 'desk_desktop_disk_mb': 1024, 'desk_desktop_pids': 1024}.items():
            computer[k] = previous.get(k, v)
    if previous.get('max_desks'):
        computer['max_desks'] = previous['max_desks']
plugins.append({'name': 'computer', 'config': computer})
conf['plugins'] = plugins
old = os.umask(0o077)
with open(path + '.tmp', 'w') as f:
    json.dump(conf, f, indent=2)
    f.write('\n')
os.umask(old)
os.replace(path + '.tmp', path)
PY
}

# write_ai_config <config.json> [endpoint]: add the ai plugin (replacing an earlier entry; the dry-run plugin goes), with
# the model server's base when one was given, else the plugin looks on the usual ports; the rest of the config is kept.
write_ai_config() {
	${SUDO:-} python3 - "$@" <<'PY'
import json, os, sys
path = sys.argv[1]
endpoint = sys.argv[2] if len(sys.argv) > 2 else ''
try:
    with open(path) as f:
        conf = json.load(f)
except FileNotFoundError:
    conf = {}
plugins = [p for p in conf.get('plugins') or [] if p.get('name') not in ('ai', 'dryrun')]
plugins.append({'name': 'ai', 'config': {'endpoint': endpoint}} if endpoint else {'name': 'ai'})
conf['plugins'] = plugins
old = os.umask(0o077)
with open(path + '.tmp', 'w') as f:
    json.dump(conf, f, indent=2)
    f.write('\n')
os.umask(old)
os.replace(path + '.tmp', path)
PY
}

# ai_found [endpoint]: the first model server that answers (the one given, else Ollama, LM Studio, llama.cpp's server) and
# how many models it offers, as one line; nothing when none answers.
ai_found() {
	python3 - "$@" <<'PY' 2>/dev/null || true
import json, sys, urllib.request
given = sys.argv[1] if len(sys.argv) > 1 else ''
servers = [(given, 'the model server')] if given else [('http://127.0.0.1:11434', 'Ollama'), ('http://127.0.0.1:1234', 'LM Studio'), ('http://127.0.0.1:8080', "llama.cpp's server")]
for base, name in servers:
    try:
        with urllib.request.urlopen(base.rstrip('/') + '/v1/models', timeout=3) as r:
            data = json.load(r).get('data') or []
    except Exception:
        continue
    models = [str(m.get('id')) for m in data if isinstance(m, dict) and m.get('id')]
    print('%s at %s with %d model%s%s' % (name, base, len(models), '' if len(models) == 1 else 's', (': ' + ', '.join(models[:5]) + (', …' if len(models) > 5 else '')) if models else ''))
    break
PY
}

write_worker_config() {
	# sudo keeps no environment: the one switch the config needs goes through env.
	${SUDO:-} env OPENVIBE_SERVE_OTHERS="${SERVE_OTHERS:-0}" python3 - "$@" <<'PY'
import json, os, sys
path, uid, gid = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
node = sys.argv[4] if len(sys.argv) > 4 else ''
codes = sys.argv[5] if len(sys.argv) > 5 else ''
try:
    with open(path) as f:
        conf = json.load(f)
except FileNotFoundError:
    conf = {}
worker = conf.get('worker') or {}
worker.update({
    'enabled': True,
    'run_as': {'uid': uid, 'gid': gid},
    'allow_same_user': False,
    'egress': 'public',
})
caps = worker.get('caps') or {}
for k, v in {
    'max_ttl_ms': 3600000, 'max_wall_ms': 3600000, 'max_cpu_ms': 3600000, 'max_mem_bytes': 4 << 30,
    'max_output_bytes': 1 << 20, 'max_jobs': 1, 'max_cpu_millis': 2000, 'max_pids': 512,
    'max_disk_bytes': 3 << 30, 'max_vm_bytes': 64 << 40,
}.items():
    caps.setdefault(k, v)
worker['caps'] = caps
# A job resolves names only through resolvers it can reach by address (docs/worker.md, "DNS"): two public ones, kept
# when the owner already chose others.
worker.setdefault('dns', ['1.1.1.1', '9.9.9.9'])
functions = [f for f in worker.get('functions') or [] if f.get('name') != 'openvibe-codes']
if node and codes:
    previous = next((f for f in worker.get('functions') or [] if f.get('name') == 'openvibe-codes'), {})
    env = {'HOME': '/tmp', 'OPENVIBE_CODES_HOME': '/tmp/.openvibe-codes', 'PATH': '/usr/local/bin:/usr/bin:/bin'}
    for k, v in (previous.get('env') or {}).items():
        env.setdefault(k, v)
    for k in ('DEEPSEEK_API_KEY', 'ANTHROPIC_API_KEY', 'OPENAI_API_KEY', 'GITHUB_TOKEN'):
        env.setdefault(k, '')
    # The act binary the installer fetched and checked for check jobs (kept when the owner named another).
    if os.path.isfile(os.path.join(codes, 'act')):
        env.setdefault('OPENVIBE_CODES_ACT_BIN', os.path.join(codes, 'act'))
    # interactive: an agent's own sign-in reads the code its page shows (job_stdin); sandbox: each person's jobs get
    # their own persistent /sandbox, so a sign-in is theirs alone on a machine that serves others (12-10: the entry was
    # written without both, so every install or self-update dropped them: ov-th-van-1's sign-ins lost their input and
    # the runner stopped the agent 5 s after it started). An owner who set either to false keeps that.
    functions.append({
        'name': 'openvibe-codes', 'version': '1.0.0', 'class': 'code',
        'command': [node, os.path.join(codes, 'node_modules', 'openvibe-codes', 'bin', 'openvibe-codes.js'), 'job'],
        'artifact_dir': codes, 'env': env,
        'interactive': previous.get('interactive', True) is not False,
        'sandbox': previous.get('sandbox', True) is not False,
    })
worker['functions'] = functions
# Other people's jobs too (--serve-others); a second run without the flag keeps the owner's earlier choice.
if os.environ.get('OPENVIBE_SERVE_OTHERS') == '1':
    worker['serve_others'] = True
conf['worker'] = worker
old = os.umask(0o077)
with open(path + '.tmp', 'w') as f:
    json.dump(conf, f, indent=2)
    f.write('\n')
os.umask(old)
os.replace(path + '.tmp', path)
PY
}

if [ -n "${OPENVIBE_INSTALL_WORKER_CONFIG_ONLY:-}" ]; then
	write_worker_config "$OPENVIBE_INSTALL_WORKER_CONFIG_ONLY" "${OPENVIBE_JOB_UID:?}" "${OPENVIBE_JOB_GID:?}" \
		${OPENVIBE_NODEJS:+"$OPENVIBE_NODEJS"} ${OPENVIBE_CODES_DIR:+"$OPENVIBE_CODES_DIR"}
	exit 0
fi
if [ -n "${OPENVIBE_INSTALL_AI_CONFIG_ONLY:-}" ]; then
	[ "$AI" = 1 ] || die "OPENVIBE_INSTALL_AI_CONFIG_ONLY needs --ai or --ai-endpoint"
	write_ai_config "$OPENVIBE_INSTALL_AI_CONFIG_ONLY" ${AI_ENDPOINT:+"$AI_ENDPOINT"}
	exit 0
fi
# OPENVIBE_INSTALL_COMPUTER_CONFIG_ONLY=<config.json> with --computer LEVEL and OPENVIBE_COMPUTER_HOME adds the computer
# plugin to that config and exits (scripts/test-install-computer-config.sh).
if [ -n "${OPENVIBE_INSTALL_COMPUTER_CONFIG_ONLY:-}" ]; then
	[ "$DESK_HOST" = 0 ] || [ -n "$COMPUTER" ] || COMPUTER=trusted
	case "$COMPUTER" in observe|ask|trusted|full) ;; *) die "--computer is observe, ask, trusted or full" ;; esac
	write_computer_config "$OPENVIBE_INSTALL_COMPUTER_CONFIG_ONLY" "$COMPUTER" "${OPENVIBE_COMPUTER_HOME:?}" "$DESK_LENDS"
	[ "$DESK_HOST" != shared ] || write_worker_config "$OPENVIBE_INSTALL_COMPUTER_CONFIG_ONLY" "${OPENVIBE_JOB_UID:-999}" "${OPENVIBE_JOB_GID:-999}"
	exit 0
fi
# OPENVIBE_INSTALL_PLAN_LOGINS_CONFIG_ONLY=<config.json> with --plan-logins writes the login files it finds into that
# config's worker.plan_logins and exits (no root, no service; scripts/test-install-plan-logins.sh).
if [ -n "${OPENVIBE_INSTALL_PLAN_LOGINS_CONFIG_ONLY:-}" ]; then
	[ "$PLAN_LOGINS" = 1 ] || die "OPENVIBE_INSTALL_PLAN_LOGINS_CONFIG_ONLY needs --plan-logins"
	_tmp="$(mktemp -d)"
	trap 'rm -rf "$_tmp"' EXIT
	plan_logins_scan "$PLAN_HOME" "$_tmp/paths"
	write_plan_logins "$OPENVIBE_INSTALL_PLAN_LOGINS_CONFIG_ONLY" "$_tmp/paths"
	exit 0
fi

# Root for the service, /usr/local/bin and /etc.
SUDO=""

# ---- the Adeept kit's stock server: never run it (fixed admin:123456 login on 0.0.0.0:8888, MJPEG on :5000) ----
# Its installer autostarts it from the user's crontab (or root's, with an @reboot line) or from /etc/rc.local,
# depending on kit version. Besides the systemd unit and any running process, comment out those autostart lines
# (marked, never deleted) so they cannot start it again.
STOCK_SERVER_RE='Server_(Ordinary|Mecanum)Wheels/(WebServer|APPServer|GUIServer|app)\.py'
STOCK_SERVER_MARKER='#openvibe-link-disabled:'
# Root's crontab is always scanned. Scan the invoking user's crontab on the normal install path or through sudo.
# From a plain root shell (sudo -i, root login), use the kit's usual owner pi when that account exists.
CRON_USER="${SUDO_USER:-$(id -un 2>/dev/null || printf '%s' root)}"
if [ "$CRON_USER" = root ] && id pi >/dev/null 2>&1; then CRON_USER=pi; fi

# Comment out the stock-server lines in one crontab-like file: read $1, write $2, print one line per disabled
# entry. A line whose first non-blank character is "#" is left alone, so our marker makes a second run a no-op.
disable_stock_lines() {
	_src="$1" _dst="$2" _where="$3"
	: > "$_dst"
	while IFS= read -r _line || [ -n "$_line" ]; do
		_trim="${_line#"${_line%%[![:space:]]*}"}"
		if [ "${_trim#\#}" = "$_trim" ] && printf '%s\n' "$_line" | grep -Eq "$STOCK_SERVER_RE"; then
			printf '%s %s\n' "$STOCK_SERVER_MARKER" "$_line" >> "$_dst"
			say "disabled the Adeept kit's stock server autostart in $_where"
		else
			printf '%s\n' "$_line" >> "$_dst"
		fi
	done < "$_src"
}

# Edit a plain crontab-like file in place (the test-override paths). No crontab command and no sudo.
disable_stock_file() {
	_file="$1" _where="$2"
	[ -f "$_file" ] || return 0
	_before="$(mktemp)" _after="$(mktemp)"
	cp "$_file" "$_before"
	disable_stock_lines "$_before" "$_after" "$_where"
	if ! cmp -s "$_before" "$_after"; then cp "$_after" "$_file"; fi
	rm -f "$_before" "$_after"
}

# Comment out stock-server lines in one user's crontab and reinstall it only if it changed.
disable_stock_crontab() {
	_user="$1"
	command -v crontab >/dev/null 2>&1 || return 0
	_before="$(mktemp)" _after="$(mktemp)"
	$SUDO crontab -u "$_user" -l > "$_before" 2>/dev/null || true
	if [ ! -s "$_before" ]; then rm -f "$_before" "$_after"; return 0; fi
	disable_stock_lines "$_before" "$_after" "the crontab of $_user"
	if ! cmp -s "$_before" "$_after"; then $SUDO crontab -u "$_user" "$_after" || true; fi
	rm -f "$_before" "$_after"
}

# Comment out stock-server lines in rc.local (the real path; needs root to write it back).
disable_stock_rc_local() {
	_rc="$1"
	[ -f "$_rc" ] || return 0
	_before="$(mktemp)" _after="$(mktemp)"
	$SUDO cp "$_rc" "$_before" 2>/dev/null || { rm -f "$_before" "$_after"; return 0; }
	disable_stock_lines "$_before" "$_after" "$_rc"
	if ! cmp -s "$_before" "$_after"; then $SUDO cp "$_after" "$_rc" || true; fi
	rm -f "$_before" "$_after"
}

disable_stock_server() {
	# The OPENVIBE_* file overrides are test-only: when any is set they point the crontab/rc.local checks at temp
	# files, so skip the real systemd and running-process branches too (a test must touch no service or process).
	if [ -z "${OPENVIBE_CRONTAB_ROOT:-}${OPENVIBE_CRONTAB_USER:-}${OPENVIBE_RC_LOCAL:-}" ]; then
		if command -v systemctl >/dev/null 2>&1; then
			unit=Adeept_Robot.service
			if systemctl is-enabled "$unit" >/dev/null 2>&1 || systemctl is-active "$unit" >/dev/null 2>&1; then
				say "disabling the Adeept kit's stock server ($unit): it listens on 0.0.0.0:8888 with a fixed password"
				$SUDO systemctl disable --now "$unit" || true
			fi
		fi
		if command -v pgrep >/dev/null 2>&1 && pgrep -f "$STOCK_SERVER_RE" >/dev/null 2>&1; then
			say "stopping a running Adeept stock server process"
			$SUDO pkill -f "$STOCK_SERVER_RE" || true
		fi
	fi
	# Autostart: root's crontab and the invoking user's, then rc.local. OPENVIBE_CRONTAB_* / OPENVIBE_RC_LOCAL
	# are test-only file overrides so the checks can run without root and without touching the real system.
	if [ -n "${OPENVIBE_CRONTAB_ROOT:-}" ]; then
		disable_stock_file "$OPENVIBE_CRONTAB_ROOT" "the root crontab"
	else
		disable_stock_crontab root
	fi
	if [ -n "${OPENVIBE_CRONTAB_USER:-}" ]; then
		disable_stock_file "$OPENVIBE_CRONTAB_USER" "the crontab of ${CRON_USER:-$(id -un 2>/dev/null || printf '%s' root)}"
	elif [ -n "$CRON_USER" ] && [ "$CRON_USER" != root ]; then
		disable_stock_crontab "$CRON_USER"
	fi
	if [ -n "${OPENVIBE_RC_LOCAL:-}" ]; then
		disable_stock_file "$OPENVIBE_RC_LOCAL" "rc.local ($OPENVIBE_RC_LOCAL)"
	else
		disable_stock_rc_local /etc/rc.local
	fi
}

# Test hook: run only the stock-server check against the OPENVIBE_* file overrides, then stop.
if [ "${OPENVIBE_INSTALL_STOCK_ONLY:-0}" = 1 ]; then
	disable_stock_server
	exit 0
fi

if [ "$(id -u)" -ne 0 ]; then
	command -v sudo >/dev/null 2>&1 || die "run as root (sudo is not installed)"
	SUDO="sudo"
fi

# Use the same recovery driver for a manual installer and a timer.
write_update_driver() {
	cat <<'LINK_UPDATE_PY'
#!/usr/bin/env python3
"""Update an idle systemd Link, or finish a recorded recovery before looking for releases."""
import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import shlex
import shutil
import signal
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request

OWNER = os.geteuid()
REPO = os.environ.get("OPENVIBE_LINK_REPO", "https://github.com/OpenVibers/OpenVibe.Link")
UPDATE = Path(os.environ.get("OPENVIBE_LINK_UPDATE_DIR", "/var/lib/openvibe-link-update"))
ARGS = Path(os.environ.get("OPENVIBE_LINK_INSTALL_ARGS", str(UPDATE / "install-args")))
OFF = Path(os.environ.get("OPENVIBE_LINK_NO_AUTO_UPDATE", str(UPDATE / "no-auto-update")))
STATE = Path(os.environ.get("OPENVIBE_LINK_STATE", "/var/lib/openvibe-link"))
CONF = Path(os.environ.get("OPENVIBE_LINK_CONF", "/etc/openvibe-link"))
UNIT_DIR = Path(os.environ.get("OPENVIBE_LINK_UNITS", "/etc/systemd/system"))
# Fedora's image-based systems keep /usr/local as a link into /var: the folder it stands for is what is checked and used.
HELPERS = Path(os.path.realpath(os.environ.get("OPENVIBE_LINK_HELPERS", "/usr/local/lib/openvibe-link")))
BIN = Path(os.environ.get("OPENVIBE_LINK_BINARY", "/usr/local/bin/openvibe-link"))
BIN = Path(os.path.realpath(BIN.parent)) / BIN.name
LOCAL = Path(os.path.realpath("/usr/local"))
CTL = "openvibe-link.service"
UNITS = (CTL, "openvibe-link-update.service", "openvibe-link-update.timer",
         "openvibe-link-headless-shell.service", "openvibe-link-headless-shell.timer")
# The Link answers status only after its start-time bind (up to 30 s, main.go bindOnStartWait); wait past that.
ACTIVATION_WAIT = float(os.environ.get("OPENVIBE_LINK_ACTIVATION_WAIT", "60"))
WAIT = float(os.environ.get("OPENVIBE_LINK_UPDATE_WAIT", "5400"))
STEP = max(0.05, float(os.environ.get("OPENVIBE_LINK_UPDATE_STEP", "20")))
SEMVER = r"(\d+)\.(\d+)\.(\d+)"
NOFOLLOW = os.O_NOFOLLOW | os.O_CLOEXEC
DIRECTORY = NOFOLLOW | os.O_DIRECTORY


def run(argv, timeout=30, **kwargs):
    if not kwargs.get("start_new_session"):
        return subprocess.run(argv, capture_output=True, text=True, timeout=timeout, **kwargs)
    # A timed-out installer must not keep changing the pair while rollback is restoring it.
    with subprocess.Popen(argv, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, **kwargs) as child:
        try:
            code = child.wait(timeout=timeout)
        except (subprocess.TimeoutExpired, KeyboardInterrupt):
            try:
                os.killpg(child.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            child.wait()
            raise
    return subprocess.CompletedProcess(argv, code)


def check(st, owners, kind, label):
    if (st.st_uid not in owners or not kind(st.st_mode) or st.st_mode & 0o022 or
            (stat.S_ISREG(st.st_mode) and (st.st_nlink != 1 or st.st_mode & 0o6000))):
        raise ValueError("unsafe updater input: " + str(label))
    return st


def shared(p):
    """The machine's own folders for programs, /usr/local, its bin and its lib: not ours to judge. Node unpacked there leaves them with the
    number of the machine that built it, a Debian upgraded over the years lets the group staff write, some people take them over for npm.
    Whoever may write there chooses what this machine runs with or without an update. Everything of the Link's own stays strict."""
    return p in (LOCAL, BIN.parent, HELPERS.parent)


def parents(path):
    if not path.is_absolute() or ".." in path.parts:
        raise ValueError("updater paths must be absolute and canonical")
    for p in reversed(path.parents):
        st = p.lstat()
        if shared(p) and stat.S_ISDIR(st.st_mode) and not st.st_mode & 0o002:
            continue
        # A sticky shared ancestor may hold a private, verified leaf (including a temporary test root).
        if st.st_uid not in (0, OWNER) or not stat.S_ISDIR(st.st_mode) or (
                st.st_mode & 0o022 and not st.st_mode & stat.S_ISVTX):
            raise ValueError("unsafe updater directory: " + str(p))


def open_regular(path, owners):
    fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK | NOFOLLOW)
    try:
        check(os.fstat(fd), owners, stat.S_ISREG, path)
        return os.fdopen(fd, "rb")
    except BaseException:
        os.close(fd)
        raise


def trusted_read(path):
    parents(path)
    with open_regular(path, {OWNER}) as f:
        return f.read()


def sync_dir(path):
    fd = os.open(path, os.O_RDONLY | DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def write_json(path, value):
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as f:
        tmp = Path(f.name)
        try:
            json.dump(value, f)
            f.flush()
            os.fsync(f.fileno())
            os.replace(tmp, path)
            sync_dir(path.parent)
        finally:
            tmp.unlink(missing_ok=True)


def version(text):
    # A release is built with its tag name (dist.sh), so the binary and its status say "v0.96.1".
    m = re.fullmatch("v?" + SEMVER, str(text).strip())
    return list(map(int, m.groups())) if m else None


def tag_of(v):
    if not isinstance(v, list) or len(v) != 3 or any(type(n) is not int or n < 0 for n in v):
        raise ValueError("invalid recovery version")
    return "v%d.%d.%d" % tuple(v)


def installed():
    try:
        parents(BIN)
        with open_regular(BIN, {OWNER}):
            pass
        r = run([BIN, "--version"])
        # "openvibe-link v0.96.1 linux/amd64": the name, the version, then the platform main.go adds.
        m = re.fullmatch(r"openvibe-link (\S+)(?: [a-z0-9]+/[a-z0-9_]+)?", r.stdout.strip())
        return version(m.group(1)) if r.returncode == 0 and m else None
    except FileNotFoundError:
        return None
    except subprocess.SubprocessError:
        return None


def status():
    try:
        r = run([BIN, "status", "--json"], timeout=10)
        s = json.loads(r.stdout) if r.returncode == 0 else None
        return s if isinstance(s, dict) and version(s.get("version")) else {}
    except (OSError, ValueError, subprocess.SubprocessError):
        return {}


def latest():
    req = urllib.request.Request(REPO + "/releases/latest", headers={"User-Agent": "openvibe-link-update"})
    with urllib.request.urlopen(req, timeout=30) as r:
        m = re.search(r"/tag/v" + SEMVER + "$", r.geturl())
    return list(map(int, m.groups())) if m else None


def busy():
    s = status()
    if (not isinstance(s.get("screen"), dict) or "state" not in s["screen"] or "jobs" not in s
            or s["jobs"] is not None and not isinstance(s["jobs"], list)):
        return "idle status is unavailable"
    if s.get("jobs"):
        return "%d job(s) running" % len(s["jobs"])
    if s["screen"]["state"] != "off":
        return "the screen is live"
    if s.get("desk_stream"):
        return "a desk is streaming"
    return None


def get(url, path):
    req = urllib.request.Request(url, headers={"User-Agent": "openvibe-link-update"})
    with urllib.request.urlopen(req, timeout=120) as r, path.open("xb") as f:
        shutil.copyfileobj(r, f)


def unit_value(key):
    r = run(["systemctl", "show", "-p", key, "--value", CTL])
    return r.stdout.strip() if r.returncode == 0 else ""


def quiesce():
    # A managed Link refuses CmdQuit. Do not set or clear the owner's Stop latch to service it.
    # A successful stop job must also leave neither the main process nor a control process alive.
    r = run(["systemctl", "stop", CTL], timeout=60)
    return (r.returncode == 0 and unit_value("ActiveState") in ("inactive", "failed")
            and unit_value("MainPID") == "0" and unit_value("ControlPID") == "0"
            and unit_value("TasksCurrent") in ("0", "[not set]", "18446744073709551615"))


def activated(v, wait_s=None):
    end = time.monotonic() + (ACTIVATION_WAIT if wait_s is None else wait_s)
    while True:
        if installed() == v and unit_value("ActiveState") == "active" and version(status().get("version")) == v:
            return True
        left = end - time.monotonic()
        if left <= 0:
            return False
        time.sleep(min(STEP, left))


def service_start(v, reload_units=False):
    if reload_units and run(["systemctl", "daemon-reload"], timeout=60).returncode:
        return False
    return not run(["systemctl", "start", CTL], timeout=60).returncode and activated(v)


DB_ENDINGS = tuple(ext + tail for ext in (".db", ".sqlite", ".sqlite3")
                   for tail in ("", "-wal", "-shm", "-journal"))


def adopt(fd, name, deep=True):
    """Gives one item to the account the service runs as; a folder first, then what is in it, so nobody else can change a folder that is
    being read. Works on what was opened, never on a name that may have changed since; a link is given itself, never followed."""
    st = os.stat(name, dir_fd=fd, follow_symlinks=False)
    if stat.S_ISLNK(st.st_mode):
        if st.st_uid != OWNER:
            os.chown(name, OWNER, os.getegid(), dir_fd=fd, follow_symlinks=False)
        return
    is_dir = stat.S_ISDIR(st.st_mode)
    src = os.open(name, os.O_RDONLY | os.O_NONBLOCK | (DIRECTORY if is_dir else NOFOLLOW), dir_fd=fd)
    try:
        got = os.fstat(src)
        check(got, {got.st_uid}, stat.S_ISDIR if is_dir else stat.S_ISREG, name)
        if got.st_uid != OWNER:
            os.fchown(src, OWNER, os.getegid())
        if is_dir and deep:
            for n in sorted(os.listdir(src)):
                adopt(src, n)
    finally:
        os.close(src)


def adopt_install():
    """Link 0.97.1: a machine set up with an account of its own that later became a worker runs its service as root, while its folders stayed
    with that account and its plugins kept the number of the machine that built them. The snapshot takes only what the service's account
    owns, so what the service already runs is handed to it first. Everything the snapshot does not read stays as it is."""
    for top in (STATE, CONF):
        parents(top)
        fd = os.open(top.parent, os.O_RDONLY | DIRECTORY)
        try:
            adopt(fd, top.name, deep=(top == CONF))
        except FileNotFoundError:
            pass   # the snapshot decides about what is missing
        finally:
            os.close(fd)
    fd = live_parent(STATE / "_", {OWNER})
    try:
        for n in sorted(os.listdir(fd)):
            if n in ("plugins", "venv", "firstrun.json") or n.endswith(DB_ENDINGS):
                adopt(fd, n)
    finally:
        os.close(fd)


def db_names(user_uid):
    fd = live_parent(STATE / "_", {OWNER, user_uid})
    try:
        names = [n for n in os.listdir(fd) if n.endswith(DB_ENDINGS)]
        for name in names:
            check(os.stat(name, dir_fd=fd, follow_symlinks=False), {OWNER, user_uid}, stat.S_ISREG, name)
        return sorted(names)
    finally:
        os.close(fd)


def roots(db):
    paths = {"binary": BIN, "desk-binary": BIN.with_name("ov-desk"),
             "conf": CONF, "plugins": STATE / "plugins", "venv": STATE / "venv",
             "first-run": STATE / "firstrun.json"}
    paths.update({"db." + n: STATE / n for n in db})
    paths.update({"unit." + n + suffix: UNIT_DIR / (n + suffix) for n in UNITS for suffix in ("", ".d")})
    paths.update({"helper." + n: HELPERS / n for n in ("update-link", "update-headless-shell")})
    return paths


def capture(fd, name, dest, owners, allow_links, nested=False):
    st = os.stat(name, dir_fd=fd, follow_symlinks=False)
    mode = stat.S_IMODE(st.st_mode)
    if allow_links and nested and stat.S_ISLNK(st.st_mode) and st.st_uid in owners:
        # A venv's interpreter/lib links are opaque data. Never dereference them or put links in the backup.
        return [st.st_uid, st.st_gid, mode, "link", os.readlink(name, dir_fd=fd)]
    is_dir = stat.S_ISDIR(st.st_mode)
    src = os.open(name, os.O_RDONLY | os.O_NONBLOCK | (DIRECTORY if is_dir else NOFOLLOW), dir_fd=fd)
    try:
        got = check(os.fstat(src), owners, stat.S_ISDIR if is_dir else stat.S_ISREG, name)
        if (got.st_dev, got.st_ino) != (st.st_dev, st.st_ino):
            raise ValueError("updater input changed during capture")
        if is_dir:
            dest.mkdir(mode=0o700)
            records = {n: capture(src, n, dest / n, owners, allow_links, nested=True) for n in sorted(os.listdir(src))}
            sync_dir(dest)
            return [st.st_uid, st.st_gid, mode, "dir", records]
        with os.fdopen(os.dup(src), "rb") as source, dest.open("xb") as saved:
            shutil.copyfileobj(source, saved)
            saved.flush()
            os.fsync(saved.fileno())
        return [st.st_uid, st.st_gid, mode, "file", None]
    finally:
        os.close(src)


def live_parent(path, owners):
    root = path.parent
    parents(root)
    fd = os.open(root, os.O_RDONLY | DIRECTORY)
    try:
        if not shared(root):   # parents() looks at what is above it; a shared folder open to everybody was refused there
            check(os.fstat(fd), owners, stat.S_ISDIR, root)
        elif os.fstat(fd).st_mode & 0o002:
            raise ValueError("unsafe updater input: " + str(root))
        return fd
    except BaseException:
        os.close(fd)
        raise


def backup(user_uid):
    db = db_names(user_uid)
    folder = Path(tempfile.mkdtemp(prefix="snapshot-", dir=UPDATE))
    try:
        files = {}
        for key, path in roots(db).items():
            owners = {OWNER, user_uid} if key in ("conf", "plugins", "venv", "first-run") or key.startswith("db.") else {OWNER}
            try:
                fd = live_parent(path, owners)
                try:
                    files[key] = capture(fd, path.name, folder / key, owners, allow_links=(key == "venv"))
                finally:
                    os.close(fd)
            except FileNotFoundError:
                # An absent top-level item is different from losing a child during a copy.
                if path.exists() or path.is_symlink():
                    raise
                files[key] = None
        if not files["binary"] or files["binary"][3] != "file":
            raise ValueError("no installed binary to restore")
        write_json(folder / "manifest.json", {"db": db, "files": files})
        folder.rename(UPDATE / "backup")
        sync_dir(UPDATE)
    finally:
        if folder.exists():
            shutil.rmtree(folder)


def materialize(src, dest, spec):
    uid, gid, mode, kind, detail = spec
    if kind == "dir":
        check(src.lstat(), {OWNER}, stat.S_ISDIR, src)
        dest.mkdir(mode=0o700)
        for name, child in detail.items():
            if name in ("", ".", "..") or "/" in name:
                raise ValueError("invalid recovery entry")
            materialize(src / name, dest / name, child)
        os.chown(dest, uid, gid)
        dest.chmod(mode)
        sync_dir(dest)
    elif kind == "file":
        with open_regular(src, {OWNER}) as saved, dest.open("xb") as f:
            shutil.copyfileobj(saved, f)
            f.flush()
            os.fchown(f.fileno(), uid, gid)
            os.fchmod(f.fileno(), mode)
            os.fsync(f.fileno())
    elif kind == "link":
        dest.symlink_to(detail)
        os.chown(dest, uid, gid, follow_symlinks=False)
        return
    else:
        raise ValueError("invalid recovery file type")


def remove(path):
    try:
        s = path.lstat()
    except FileNotFoundError:
        return
    if stat.S_ISDIR(s.st_mode):
        shutil.rmtree(path)
    else:
        path.unlink()


def restore(user_uid):
    saved = UPDATE / "backup"
    check(saved.lstat(), {OWNER}, stat.S_ISDIR, saved)
    doc = json.loads(trusted_read(saved / "manifest.json"))
    db = doc["db"]
    if any(not isinstance(n, str) or n in ("", ".", "..") or "/" in n for n in db):
        raise ValueError("invalid recovery database path")
    files = doc["files"]
    paths = roots(db)
    # Older recovery records did not include the optional desk helper. Finish those
    # records without treating an unrecorded path as absent.
    if "desk-binary" not in files:
        paths.pop("desk-binary")
    if set(files) != set(paths) or not files.get("binary") or files["binary"][3] != "file":
        raise ValueError("incomplete recovery manifest")
    for key, path in paths.items():
        if not path.parent.exists() and files[key] is None:
            continue
        owners = {OWNER, user_uid} if path.parent == STATE else {OWNER}
        fd = live_parent(path, owners)
        os.close(fd)
        if files[key] is None:
            remove(path)   # absent in the snapshot: remove newly introduced state, not unrelated files
        else:
            with tempfile.TemporaryDirectory(prefix=".link-restore-", dir=path.parent) as d:
                copy = Path(d) / "original"
                materialize(saved / key, copy, files[key])
                if copy.is_dir() or (path.is_dir() and not path.is_symlink()):
                    remove(path)
                os.replace(copy, path)
        sync_dir(path.parent)
    for n in set(db_names(user_uid)) - set(db):
        remove(STATE / n)
    sync_dir(STATE)


def read_phase():
    try:
        ph = json.loads(trusted_read(UPDATE / "phase.json"))
    except FileNotFoundError:
        return None
    if (ph["phase"] not in ("quiescing", "staged", "swap", "verifying", "rollback", "done", "rolled-back")
            or tag_of(ph["version"]) != ph["tag"] or not tag_of(ph["from"])
            or type(ph["user_uid"]) is not int or ph["user_uid"] < 0):
        raise ValueError("invalid update recovery record")
    return ph


def mark(ph, phase):
    ph["phase"] = phase
    write_json(UPDATE / "phase.json", ph)


def clear_stage(ph):
    remove(UPDATE / ("stage-" + ph["tag"]))
    remove(UPDATE / "backup")
    sync_dir(UPDATE)


def recover(ph, wait_s=None):
    phase, tag = ph["phase"], ph["tag"]
    if phase in ("done", "rolled-back"):
        clear_stage(ph)  # also clears leftovers if interrupted after a terminal record
        return None
    if phase == "verifying" and activated(ph["version"], wait_s=wait_s):
        mark(ph, "done")
        clear_stage(ph)
        print("recovered: %s finished installing; activation confirmed" % tag)
        return 0
    if phase in ("quiescing", "staged"):
        # Installer never entered: don't copy over new owner changes just to restart the untouched version.
        if not service_start(ph["from"]):
            raise ValueError("original service has not recovered; keeping the recovery record")
    else:
        mark(ph, "rollback")
        if not quiesce():
            raise ValueError("service did not quiesce; keeping backup and recovery record")
        restore(ph["user_uid"])
        if not service_start(ph["from"], reload_units=True):
            raise ValueError("old service did not recover; keeping backup and recovery record")
    mark(ph, "rolled-back")
    clear_stage(ph)
    print("rolled back %s; the previous version is answering" % tag)
    return 1


def pending_recovery():
    saved = read_phase()
    return recover(saved, wait_s=min(5, ACTIVATION_WAIT)) if saved else None


def opted_out():
    try:
        trusted_read(OFF)
    except FileNotFoundError:
        return False
    return True


def asset_names():
    machine = os.uname().machine
    aliases = {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}
    arch = aliases.get(machine) or ("armv7" if machine.startswith("armv7") else None)
    if not arch:
        raise ValueError("this machine has no staged Link release")
    return ("openvibe-link-linux-" + arch, "openvibe-link-plugins.tar.gz",
            "ov-desk-linux-" + arch if arch in ("amd64", "arm64") else None)


def stage_release(stage, tag):
    binary, plugins, desk = asset_names()
    prefix = "%s/releases/download/%s/" % (REPO, tag)
    sums = stage / "SHA256SUMS"
    get(prefix + sums.name, sums)
    listed = {}
    for line in trusted_read(sums).decode().splitlines():
        found = re.fullmatch(r"([0-9a-fA-F]{64})\s+[ *]?(\S+)", line)
        if not found:
            continue
        digest, name = found.groups()
        listed.setdefault(name, []).append(digest.lower())
    names = ("install.sh", binary, plugins) + ((desk,) if desk and desk in listed else ())
    for name in names:
        if len(listed.get(name, ())) != 1:
            raise ValueError("release has no unique checksum for " + name)
        item = stage / name
        get(prefix + name, item)
        with open_regular(item, {OWNER}) as f:
            digest = hashlib.sha256()
            for chunk in iter(lambda: f.read(1024 * 1024), b""):
                digest.update(chunk)
            if digest.hexdigest() != listed[name][0]:
                raise ValueError(name + " does not match its SHA256SUMS")
    script = stage / "install.sh"
    if b"# LINK_MANAGED_RELEASE_V1" not in trusted_read(script).splitlines():
        raise ValueError("release cannot be applied as a rollback-covered update")
    with tarfile.open(stage / plugins, "r:gz") as archive:
        members = archive.getmembers()
        if not members or any(not (m.isdir() or m.isfile()) or m.name.startswith("/")
                              or ".." in Path(m.name).parts for m in members):
            raise ValueError("release plugin archive is not a regular payload")
    return script


def write_args(text):
    temp = tempfile.NamedTemporaryFile(dir=UPDATE, delete=False)
    with temp:
        temp.write((text + "\n").encode())
        temp.flush()
        os.fsync(temp.fileno())
    os.replace(temp.name, ARGS)
    sync_dir(UPDATE)


def bring_preferences():
    """Link 0.97.1: until 0.96.1 the saved flags and "no automatic updates" were kept beside the config. They come over once, before anything
    asks for them: without this the update after 0.97.0 stopped at a missing file, and a choice to stay on a version was forgotten."""
    try:
        ARGS.lstat()
        return
    except FileNotFoundError:
        pass
    try:
        (CONF / "no-auto-update").lstat()
        set_policy("0")
    except FileNotFoundError:
        pass
    text = ""
    try:
        with open_regular(CONF / "install-args", {OWNER}) as f:
            text = f.read(60001).decode().strip("\n")
        shlex.split(text)
        if len(text) > 60000:
            text = ""
    except (OSError, ValueError):
        text = ""   # nothing there, or not the installer's own file: an update keeps the running role and config, flags or not
    write_args(text)


def set_policy(policy):
    if policy == "0":
        write_json(OFF, {})
    elif policy == "1":
        OFF.unlink(missing_ok=True)
        sync_dir(UPDATE)
    elif policy != "keep":
        raise ValueError("invalid update policy")


def update(lock_fd, manual=None, policy="keep"):
    result = pending_recovery()
    if result is not None:
        return result
    if manual is not None:
        set_policy(policy)
    if manual is None and opted_out():
        print("automatic updates are off")
        return 0

    have = installed()
    want = latest() if manual in (None, "latest") else version(manual[1:] if manual.startswith("v") else manual)
    if manual not in (None, "latest") and (not want or tag_of(want) != manual):
        raise ValueError("manual version must name an exact release")
    if not have or not want:
        print("could not tell the versions apart (have %s, latest %s)" % (have, want))
        return 0
    if want <= have:
        print("current v%d.%d.%d" % tuple(have))
        return 0
    end = time.monotonic() + WAIT
    why = busy()
    while why and time.monotonic() < end:
        time.sleep(STEP)
        why = busy()
    if why:
        print("%s is out; waiting: %s" % (tag_of(want), why))
        return 0
    tag = tag_of(want)
    stage = UPDATE / ("stage-" + tag)
    remove(stage)
    stage.mkdir(mode=0o700)
    try:
        script = stage_release(stage, tag)
        # Machines predating the private argument file still keep their running role/config.
        try:
            shlex.split(trusted_read(ARGS).decode())
        except FileNotFoundError:
            if manual is None:
                raise
        if manual is None and opted_out():
            print("automatic updates are off")
            remove(stage)
            return 0
        if why := busy():
            print("%s is out; waiting: %s" % (tag, why))
            remove(stage)
            return 0
    except (OSError, ValueError, tarfile.TarError):
        remove(stage)
        raise
    account = run(["systemctl", "show", "-p", "User", "--value", CTL])
    if account.returncode or unit_value("LoadState") != "loaded":
        remove(stage)
        raise ValueError("could not confirm the installed service account")
    user = account.stdout.strip()
    uid = pwd.getpwnam(user).pw_uid if user else OWNER
    ph = {"tag": tag, "version": want, "from": have, "user_uid": uid}
    # Persist before taking the service down. A crash during quiescence or snapshot can restart the untouched pair.
    mark(ph, "quiescing")
    try:
        if not quiesce():
            raise ValueError("service did not quiesce; no snapshot or swap performed")
        if uid == OWNER:
            adopt_install()
        backup(uid)
        mark(ph, "staged")
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        print("update not applied: %s" % exc, file=sys.stderr)
        return recover({**ph, "phase": "quiescing"})
    print("updating %s to %s" % (tag_of(have), tag))
    mark(ph, "swap")
    try:
        env = dict(os.environ, OPENVIBE_LINK_MANAGED_UPDATE="1",
                   OPENVIBE_LINK_UPDATE_LOCK_FD=str(lock_fd), OPENVIBE_LINK_UPDATE_USER=user,
                   PIP_NO_CACHE_DIR="1", PIP_DISABLE_PIP_VERSION_CHECK="1")
        if user and uid != 0:
            env["SUDO_USER"] = user  # retain the managed account on personal computer installs
        # The installer also holds the lock if its parent gets interrupted; another wake won't restore underneath it.
        rc = run(["sh", script, "--version", tag, "--local", stage],
                 timeout=3600, env=env, pass_fds=(lock_fd,), start_new_session=True).returncode
        if rc == 0:
            # This program, not the payload installer, restarts the unchanged service unit.
            rc = run(["systemctl", "start", CTL], timeout=60).returncode
    except (subprocess.SubprocessError, OSError):
        rc = 1
    if rc == 0:
        mark(ph, "verifying")   # a matching process during a failed installer is not a completed installation
    return recover(ph)


def prepare_update():
    parents(UPDATE)
    UPDATE.mkdir(mode=0o700, exist_ok=True)
    state = check(UPDATE.lstat(), {OWNER}, stat.S_ISDIR, UPDATE)
    if state.st_mode & 0o077:
        raise ValueError("updater directory must be private")
    parents(HELPERS)
    HELPERS.mkdir(mode=0o755, exist_ok=True)
    check(HELPERS.lstat(), {OWNER}, stat.S_ISDIR, HELPERS)


def check_child(local):
    # The verified stage and lock are both from this transaction.
    prepare_update()
    fd = int(os.environ["OPENVIBE_LINK_UPDATE_LOCK_FD"])
    opened = check(os.fstat(fd), {OWNER}, stat.S_ISREG, "update lock")
    named = check((UPDATE / "lock").lstat(), {OWNER}, stat.S_ISREG, "update lock")
    phase = read_phase()
    if ((opened.st_dev, opened.st_ino) != (named.st_dev, named.st_ino)
            or not phase or phase["phase"] != "swap" or Path(local) != UPDATE / ("stage-" + phase["tag"])):
        raise ValueError("expected the live update transaction")
    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)


def main(argv=()):
    os.umask(0o077)
    try:
        if len(argv) == 2 and argv[0] == "--check-child":
            check_child(argv[1])
            return 0
        prepare_update()
        # Opting out remains effective while the timer is still staging. This policy
        # write never starts an install; the later release attempt needs the lock.
        if len(argv) == 3 and argv[0] == "--manual" and argv[2] == "0":
            set_policy("0")
        fd = os.open(UPDATE / "lock", os.O_WRONLY | os.O_CREAT | NOFOLLOW, 0o600)
        try:
            check(os.fstat(fd), {OWNER}, stat.S_ISREG, "update lock")
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                print("another update or recovery is running", file=sys.stderr)
                return 1 if argv else 0
            bring_preferences()
            if not argv:
                return update(fd)
            if len(argv) == 3 and argv[0] == "--manual":
                return update(fd, manual=argv[1], policy=argv[2])
            if argv == ["--hold-manual"]:
                with contextlib.redirect_stdout(sys.stderr):
                    pending_recovery()
                print("READY", flush=True)
                receipt = sys.stdin.readline(65537)
                if receipt:
                    saved = json.loads(receipt)
                    if (not isinstance(saved.get("args"), str) or len(saved["args"]) > 60000
                            or saved.get("policy") not in ("0", "1", "keep")):
                        raise ValueError("invalid installer preference record")
                    # Plain text retains compatibility with prior private install-args.
                    write_args(saved["args"])
                    set_policy(saved["policy"])
                    sys.stdin.read(1)  # do not release before provisioning is finished
                return 0
            raise ValueError("unknown update operation")
        finally:
            os.close(fd)
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError, tarfile.TarError) as exc:
        print("update refused or recovery pending: %s" % exc, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

LINK_UPDATE_PY
}

# ---- platform ----
OS="$(uname -s)"
case "$OS" in
Linux) OS=linux; BIN_DIR=/usr/local/bin; STATE=/var/lib/openvibe-link; CONF=/etc/openvibe-link ;;
Darwin) OS=darwin; BIN_DIR=/usr/local/bin; STATE="/Library/Application Support/OpenVibe Link"; CONF="$STATE" ;;
*) die "unsupported OS $OS (on Windows, download openvibe-link-windows-amd64.exe from $REPO_URL/releases)" ;;
esac
ARCH="$(uname -m)"
case "$ARCH" in
x86_64|amd64) ARCH=amd64 ;;
aarch64|arm64) ARCH=arm64 ;;
armv7l|armv7*) ARCH=armv7 ;;
armv6l) die "ARMv6 (Raspberry Pi Zero / 1) is not supported; use a Pi 3, 4, 5 or Zero 2 with a 64-bit OS" ;;
*) die "unsupported CPU $ARCH" ;;
esac
if [ "$OS" = darwin ] && [ "$ARCH" = armv7 ]; then die "unsupported platform"; fi
IS_PI=0
if [ -r /proc/device-tree/model ] && grep -q "Raspberry Pi" /proc/device-tree/model 2>/dev/null; then IS_PI=1; fi
say "platform $OS/$ARCH$( [ $IS_PI = 1 ] && printf ' (Raspberry Pi)')"

# ---- the robot's computer: its buses, its camera tools, and what is on them (the one command, or an Adeept driver) ----
# I2C carries the Adeept kit's motor and servo board and its battery ADC, SPI its lights: both on now and after a reboot
# (raspi-config applies them at once). Only missing packages are installed: i2c-tools to look at the bus, the camera
# tools the video uses, venv and lgpio for the plugins, qrencode for the code's QR.
# A robot's USB speaker hums while its amplifier is on (the owner, 2026-12-03: "it also makes a buzzing noise tho so
# maybe when no one is talking dont make it on"). A USB sound card may suspend while nothing plays: snd-usb-audio wakes
# it when a clip or a recording opens it, and the speaker driver leads each clip with a moment of silence for that.
USB_AUDIO_RULE=/etc/udev/rules.d/71-openvibe-usb-audio-rest.rules
usb_audio_rest() {
	[ -d /etc/udev/rules.d ] && [ ! -f "$USB_AUDIO_RULE" ] || return 0
	say "letting USB sound cards rest while nothing plays"
	$SUDO tee "$USB_AUDIO_RULE" >/dev/null <<'RULE' || { say "warning: could not write $USB_AUDIO_RULE"; return 0; }
# OpenVibe Link: a USB sound card (its audio control interface, class 01/01) may suspend while nothing plays.
ACTION=="add", SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_interface", ATTR{bInterfaceClass}=="01", ATTR{bInterfaceSubClass}=="01", RUN+="/bin/sh -c 'echo auto > /sys%p/../power/control'"
RULE
	# The cards already plugged in, now.
	for intf in /sys/bus/usb/devices/*:*; do
		[ "$(cat "$intf/bInterfaceClass" 2>/dev/null)/$(cat "$intf/bInterfaceSubClass" 2>/dev/null)" = 01/01 ] || continue
		[ -w "$intf/../power/control" ] || [ -n "$SUDO" ] || continue
		echo auto | $SUDO tee "$intf/../power/control" >/dev/null 2>&1 || true
	done
}

pi_prepare() {
	[ "$OS" = linux ] && [ "$IS_PI" = 1 ] || return 0
	if command -v raspi-config >/dev/null 2>&1; then
		[ "$($SUDO raspi-config nonint get_i2c 2>/dev/null)" = 0 ] ||
			{ say "turning on I2C (the kit's motor board is on it)"; $SUDO raspi-config nonint do_i2c 0 || say "warning: raspi-config could not turn on I2C"; }
		[ "$($SUDO raspi-config nonint get_spi 2>/dev/null)" = 0 ] ||
			{ say "turning on SPI (the kit's lights)"; $SUDO raspi-config nonint do_spi 0 || say "warning: raspi-config could not turn on SPI"; }
	else
		boot_config=/boot/firmware/config.txt
		[ -f "$boot_config" ] || boot_config=/boot/config.txt
		for p in i2c_arm spi; do
			if [ -f "$boot_config" ] && ! grep -Eq "^dtparam=$p=on" "$boot_config"; then
				say "turning on ${p%_arm} in $boot_config"
				printf 'dtparam=%s=on\n' "$p" | $SUDO tee -a "$boot_config" >/dev/null
			fi
			if command -v dtparam >/dev/null 2>&1; then $SUDO dtparam "$p=on" 2>/dev/null || true; fi
		done
	fi
	$SUDO modprobe i2c-dev 2>/dev/null || true
	usb_audio_rest
	command -v apt-get >/dev/null 2>&1 || return 0
	need=""
	command -v i2cdetect >/dev/null 2>&1 || need="$need i2c-tools"
	command -v rpicam-vid >/dev/null 2>&1 || command -v libcamera-vid >/dev/null 2>&1 || need="$need rpicam-apps"
	python3 -c 'import ensurepip' >/dev/null 2>&1 || need="$need python3-venv"
	python3 -c 'import lgpio' >/dev/null 2>&1 || need="$need python3-lgpio"
	[ "$CLAIM" = 0 ] || command -v qrencode >/dev/null 2>&1 || need="$need qrencode"
	[ -n "$need" ] || return 0
	say "installing:$need"
	$SUDO apt-get update -qq >/dev/null 2>&1 || true
	# shellcheck disable=SC2086 # one word per package
	if ! $SUDO apt-get install -y -qq $need >/dev/null 2>&1; then
		need=$(printf '%s' "$need" | sed 's/rpicam-apps/libcamera-apps/')   # Bullseye's name for the camera tools
		$SUDO apt-get install -y -qq $need >/dev/null 2>&1 || say "warning: apt-get could not install$need"
	fi
}

# What is on the I2C bus and which camera there is, and the kit that makes it: KIT (a profile id on openvibe.bot),
# KIT_NAME and FOUND (the evidence, |-separated) for the approval page; DRIVER unless --driver chose one.
KIT="" KIT_NAME="" FOUND="" CAMERA=""
detect_kit() {
	[ "$OS" = linux ] || return 0
	addrs=""
	if [ -n "${OPENVIBE_I2C_ADDRS+x}" ]; then
		addrs=" $OPENVIBE_I2C_ADDRS "   # test-only: the bus's addresses, as i2cdetect would print them
	elif [ -e /dev/i2c-1 ] && command -v i2cdetect >/dev/null 2>&1; then
		addrs=" $($SUDO i2cdetect -y 1 2>/dev/null | awk 'NR > 1 { for (i = 2; i <= NF; i++) if ($i ~ /^[0-9a-f][0-9a-f]$/) printf "%s ", $i }')"
	fi
	case "$addrs" in *" 5f "*) FOUND="$FOUND|PCA9685 at 0x5f" ;; esac
	case "$addrs" in *" 40 "*) FOUND="$FOUND|PCA9685 at 0x40" ;; esac
	case "$addrs" in *" 48 "*) FOUND="$FOUND|ADS7830 at 0x48" ;; esac
	case "$addrs" in *" 14 "*) FOUND="$FOUND|Robot HAT at 0x14" ;; esac
	case "$addrs" in *" 3c "*) FOUND="$FOUND|OLED at 0x3c" ;; esac
	case "$addrs" in
	*" 5f "*) KIT=adeept.adr036; KIT_NAME="Adeept ADR036 4WD"; [ "$DRIVER_GIVEN" = 1 ] || DRIVER=adeept ;;
	*)
		if { ss -ltn 2>/dev/null || netstat -ltn 2>/dev/null; } | grep -q '[:.]9090 '; then
			KIT=ros2.diffdrive; KIT_NAME="ROS 2 robot (rosbridge)"; FOUND="$FOUND|rosbridge on port 9090"
			[ "$DRIVER_GIVEN" = 1 ] || DRIVER=ros2
		fi ;;
	esac
	for lister in ${OPENVIBE_CAMERA+none} rpicam-hello libcamera-hello; do
		[ "$lister" != none ] || { CAMERA="$OPENVIBE_CAMERA"; break; }   # test-only: the camera's name
		command -v "$lister" >/dev/null 2>&1 || continue
		CAMERA=$(timeout 15 "$lister" --list-cameras 2>/dev/null | sed -n 's/^ *0 : \([A-Za-z0-9_]*\).*/\1/p' | head -n 1)
		break
	done
	if [ -z "$CAMERA" ] && [ -d /dev/v4l/by-id ]; then CAMERA=$(find /dev/v4l/by-id -mindepth 1 -maxdepth 1 -printf '%f\n' 2>/dev/null | head -n 1 | cut -c1-60); fi
	FOUND="${FOUND#|}"
	say "found: ${KIT_NAME:-no kit it knows}$( [ -n "$FOUND" ] && printf ' (%s)' "$(printf '%s' "$FOUND" | sed 's/|/, /g')"); camera: ${CAMERA:-none}"
}
# Test hook: only the detection (OPENVIBE_I2C_ADDRS and OPENVIBE_CAMERA stand in for the bus and the camera).
if [ "${OPENVIBE_INSTALL_DETECT_ONLY:-0}" = 1 ]; then
	OS=linux
	detect_kit >/dev/null
	printf 'KIT=%s\nDRIVER=%s\nFOUND=%s\nCAMERA=%s\n' "$KIT" "$DRIVER" "$FOUND" "$CAMERA"
	exit 0
fi
TMP="$(mktemp -d)"
# The installer's log, outside $TMP: kept, and its path said, only when the install fails or a step in it did.
INSTALL_LOG="$(mktemp "${TMPDIR:-/tmp}/openvibe-link-install.XXXXXX")"
install_exit() {
	rm -rf "$TMP"
	if { [ "$1" != 0 ] || [ "$KEEP_LOG" = 1 ]; } && [ -s "$INSTALL_LOG" ]; then
		printf '%s\n' "openvibe-link: what pip and the package manager said is in $INSTALL_LOG" >&2
	else
		rm -f "$INSTALL_LOG"
	fi
}
trap 'install_exit $?' EXIT
build_update_driver() { [ -s "$TMP/link-updater.py" ] || write_update_driver > "$TMP/link-updater.py"; }
if [ "$OS" = linux ] && command -v systemctl >/dev/null 2>&1 && command -v python3 >/dev/null 2>&1; then
	build_update_driver
	if [ "$MANAGED" = 1 ]; then
		python3 -I "$TMP/link-updater.py" --check-child "$LOCAL" || die "missing verified update transaction"
		CLAIM=0
	elif [ "$SERVICE" = 1 ] && [ -f /etc/systemd/system/openvibe-link.service ] &&
	     [ -z "$CODE$SETUP$LOCAL" ] && { [ -z "$SAVED_ARGS" ] || [ "$SAVED_ARGS" = " '--no-claim'" ]; }; then
		# Manual release upgrades use the same transaction as automatic ones.
		$SUDO python3 -I "$TMP/link-updater.py" --manual "$TAG" "$UPDATE_POLICY"
		exit $?
	else
		# Explicit provisioning or reconfiguration also waits for recovery and holds the
		# transaction lock. Shell redirects are opened as the caller, not by sudo.
		mkfifo "$TMP/manual-hold" "$TMP/manual-ready"
		$SUDO python3 -I "$TMP/link-updater.py" --hold-manual < "$TMP/manual-hold" > "$TMP/manual-ready" &
		guard=$!
		exec 9> "$TMP/manual-hold"
		if ! IFS= read -r ready < "$TMP/manual-ready" || [ "$ready" != READY ]; then
			die "could not enter the serialized Link installer"
		fi
	fi
elif [ "$MANAGED" = 1 ]; then
	die "managed updates require the Linux service and Python"
fi
if [ "$MANAGED" != 1 ]; then
	if [ "$CLAIM" = 1 ] || [ "$DRIVER" = adeept ] || [ "$DRIVER" = adeept-mecanum ]; then pi_prepare; fi
	[ "$CLAIM" = 0 ] || detect_kit
fi

# Most of the time goes into the steps that say nothing (a download, a Python environment, ffmpeg): said once.
[ "$QUIET" = 0 ] || tell "setting up this machine; it takes a minute or two"
# ---- download ----
# Downloaded or from --local DIR (offline: an unpacked tarball, or the release files copied over), every file is checked
# against the release's SHA256SUMS before anything here changes. A file with no line there counts as unchecked, not good
# (12-23, plan 313: --local installed whatever it found, and a SHA256SUMS without the plugin bundle's line passed).
BIN_NAME="openvibe-link-$OS-$ARCH"
# sums_ok FILE...: each FILE in $TMP has its own line in $TMP/SHA256SUMS and matches it.
sums_ok() {
	( cd "$TMP" || exit 1
	  : > sums
	  for f in "$@"; do
		line="$(awk -v f="$f" '$2 == f || $2 == "*" f { print; exit }' SHA256SUMS)"
		[ -n "$line" ] || exit 1
		printf '%s\n' "$line" >> sums
	  done
	  if command -v sha256sum >/dev/null 2>&1; then sha256sum -c sums >/dev/null 2>&1
	  else shasum -a 256 -c sums >/dev/null 2>&1; fi )
}
if [ -n "$LOCAL" ]; then
	cp "$LOCAL/$BIN_NAME" "$TMP/$BIN_NAME" || die "$LOCAL/$BIN_NAME not found"
	cp "$LOCAL/openvibe-link-plugins.tar.gz" "$TMP/" || die "$LOCAL/openvibe-link-plugins.tar.gz not found"
	cp "$LOCAL/SHA256SUMS" "$TMP/SHA256SUMS" || die "$LOCAL/SHA256SUMS not found: an offline install needs the release's SHA256SUMS beside its files"
	sums_ok "$BIN_NAME" openvibe-link-plugins.tar.gz || die "$LOCAL: $BIN_NAME or the plugin bundle is missing from SHA256SUMS or does not match it: refusing to install"
else
	if [ "$TAG" = latest ]; then
		BASE="${OPENVIBE_LINK_BASE:-$REPO_URL/releases/latest/download}"
	else
		BASE="${OPENVIBE_LINK_BASE:-$REPO_URL/releases/download/$TAG}"
	fi
	fetch() {
		if command -v curl >/dev/null 2>&1; then curl -fsSL --retry 3 -o "$2" "$1"
		elif command -v wget >/dev/null 2>&1; then wget -q -O "$2" "$1"
		else die "curl or wget is needed"; fi
	}
	say "downloading $BIN_NAME"
	fetch "$BASE/$BIN_NAME" "$TMP/$BIN_NAME" || die "download failed: $BASE/$BIN_NAME"
	fetch "$BASE/openvibe-link-plugins.tar.gz" "$TMP/openvibe-link-plugins.tar.gz" || die "download failed: plugin bundle"
	fetch "$BASE/SHA256SUMS" "$TMP/SHA256SUMS" || die "download failed: SHA256SUMS"
	sums_ok "$BIN_NAME" openvibe-link-plugins.tar.gz || die "checksum missing or mismatched for $BIN_NAME or the plugin bundle: refusing to install"
fi

# ---- binary ----
$SUDO install -m 0755 "$TMP/$BIN_NAME" "$BIN_DIR/openvibe-link"
tell "installed $BIN_DIR/openvibe-link ($("$BIN_DIR/openvibe-link" version))"

# ---- ov-desk (Linux): the lent desktop's Rust helper, the computer plugin's first choice ----
# Optional: a release without it (before v0.74) or a failed check leaves the Go helper (`openvibe-link desk-display`).
if [ "$OS" = linux ] && { [ "$ARCH" = amd64 ] || [ "$ARCH" = arm64 ]; }; then
	DESK_NAME="ov-desk-linux-$ARCH"
	desk_ok=""
	if [ -n "$LOCAL" ]; then
		[ -s "$LOCAL/$DESK_NAME" ] && cp "$LOCAL/$DESK_NAME" "$TMP/$DESK_NAME"
	else
		fetch "$BASE/$DESK_NAME" "$TMP/$DESK_NAME" 2>/dev/null || rm -f "$TMP/$DESK_NAME"
	fi
	if [ -s "$TMP/$DESK_NAME" ]; then
		if sums_ok "$DESK_NAME"; then desk_ok=1
		else say "warning: $DESK_NAME is missing from SHA256SUMS or does not match it: not installed (the Go helper stays)"; fi
	fi
	if [ -n "$desk_ok" ]; then
		$SUDO install -m 0755 "$TMP/$DESK_NAME" "$BIN_DIR/ov-desk"
		say "installed $BIN_DIR/ov-desk (lent desktops: the Rust helper)"
	fi
fi

# ---- service account (Linux): hardware groups, no login ----
# A worker (--worker) runs the service as root: the job sandbox's run_as and its public egress (a veth, NAT and the
# Link's nftables table) need it, and each job still runs as the unprivileged openvibe-job user.
SVC_USER=""
if [ "$WORKER" = 1 ] && [ "$OS" != linux ]; then die "--worker is for Linux"; fi
COMPUTER_HOME=""
if [ "$MANAGED" = 1 ]; then
	SVC_USER="${OPENVIBE_LINK_UPDATE_USER:-}"
	[ "$SVC_USER" != root ] || SVC_USER=""
elif [ "$DESK_HOST" = shared ]; then
	# A desk host for other people: the service runs as root, which the desk sandbox needs (namespaces, a cgroup per
	# desk, its network), and every desk's browser runs in it as the unprivileged openvibe-job, as a worker's jobs do.
	[ "$OS" = linux ] || die "--desk-host --shared is for Linux (namespaces and cgroup v2)"
	[ "$WORKER" = 0 ] || die "--desk-host --shared already runs the worker's sandbox for its desks; leave out --worker"
	[ -n "$COMPUTER" ] || COMPUTER=trusted
	COMPUTER_HOME=/var/lib/openvibe-desk
	$SUDO mkdir -p "$COMPUTER_HOME/desks"
	$SUDO chown -R root:root "$COMPUTER_HOME"
	$SUDO chmod 700 "$COMPUTER_HOME"
elif [ "$DESK_HOST" = 1 ]; then
	# A desk host: the desks run as an account of their own, never the person's, so an agent there never reaches the
	# owner's files, browser or sessions. --computer still sets the level (trusted by default).
	[ "$OS" = linux ] || die "--desk-host is for Linux (desks are Xvfb displays)"
	[ "$WORKER" = 0 ] || die "--desk-host and --worker cannot share a machine yet (the worker's service runs as root)"
	[ -n "$COMPUTER" ] || COMPUTER=trusted
	SVC_USER=openvibe-desk
	COMPUTER_HOME=/var/lib/openvibe-desk
	if ! id "$SVC_USER" >/dev/null 2>&1; then
		$SUDO useradd --system --create-home --home-dir "$COMPUTER_HOME" --shell /usr/sbin/nologin --user-group "$SVC_USER" 2>/dev/null ||
			$SUDO adduser --system --home "$COMPUTER_HOME" --shell /usr/sbin/nologin --group "$SVC_USER"
	fi
	$SUDO mkdir -p "$COMPUTER_HOME/desks"
	$SUDO chown -R "$SVC_USER": "$COMPUTER_HOME"
	$SUDO chmod 700 "$COMPUTER_HOME"
elif [ -n "$COMPUTER" ]; then
	case "$COMPUTER" in observe|ask|trusted|full) ;; *) die "--computer is observe, ask, trusted or full" ;; esac
	[ "$OS" = linux ] || die "--computer is for Linux in this installer (docs/computer.md: run the Link in your own session elsewhere)"
	[ "$WORKER" = 0 ] || die "--computer and --worker cannot share a machine yet (the worker's service runs as root)"
	SVC_USER="${SUDO_USER:-$(id -un)}"
	[ "$SVC_USER" != root ] || die "--computer runs the Link as your own account: run the installer from it (it uses sudo itself), not as root"
	COMPUTER_HOME=$(getent passwd "$SVC_USER" | cut -d: -f6)
	if [ -z "$COMPUTER_HOME" ] || [ ! -d "$COMPUTER_HOME" ]; then die "no home folder for $SVC_USER"; fi
fi
case "$COMPUTER" in ""|observe|ask|trusted|full) ;; *) die "--computer is observe, ask, trusted or full" ;; esac
KEEP_USER=""
if [ "$MANAGED" != 1 ]; then
if [ "$OS" = linux ] && [ "$SERVICE" = 1 ] && [ "$WORKER" = 0 ] && [ -z "$COMPUTER" ] && [ "$DESK_HOST" != shared ]; then
	KEEP_USER=$(installed_service_user)
fi
if [ -n "$KEEP_USER" ] && [ "$KEEP_USER" != openvibe-link ]; then
	# An update with no role flags: the service keeps the account it was installed with (root for a worker or a shared
	# desk host, the owner for a computer).
	if [ "$KEEP_USER" = root ]; then SVC_USER=""; else SVC_USER="$KEEP_USER"; fi
	say "keeping the service's account ($KEEP_USER) as it was installed; give the flags again to change it"
elif [ "$OS" = linux ] && [ "$SERVICE" = 1 ] && [ "$WORKER" = 0 ] && [ -z "$COMPUTER" ] && [ "$DESK_HOST" != shared ]; then
	SVC_USER=openvibe-link
	if ! id "$SVC_USER" >/dev/null 2>&1; then
		$SUDO useradd --system --home-dir "$STATE" --no-create-home --shell /usr/sbin/nologin "$SVC_USER" 2>/dev/null ||
			$SUDO adduser --system --home "$STATE" --no-create-home --shell /usr/sbin/nologin "$SVC_USER"
	fi
	for g in gpio i2c spi video audio dialout plugdev render; do
		if getent group "$g" >/dev/null 2>&1; then $SUDO usermod -a -G "$g" "$SVC_USER"; fi
	done
fi
$SUDO mkdir -p "$CONF" "$STATE"
$SUDO chmod 700 "$CONF" "$STATE"
fi

# ---- plugins and their Python environment ----
command -v python3 >/dev/null 2>&1 || die "python3 is needed for the plugins (sudo apt install python3 python3-venv)"
$SUDO rm -rf "$STATE/plugins"
$SUDO mkdir -p "$STATE/plugins"
$SUDO tar -xzf "$TMP/openvibe-link-plugins.tar.gz" -C "$STATE/plugins"
# Only their owner may change them, however the bundle was packed: the next update's snapshot insists on it.
$SUDO chmod -R go-w "$STATE/plugins"
NEW_VENV=0
if [ ! -x "$STATE/venv/bin/python" ]; then
	# A fresh Ubuntu or Debian server (a rented VPS) has python3 without venv: add it rather than stop (12-05, a TierHive
	# Ubuntu 24.04 VPS stopped here).
	if [ "$MANAGED" != 1 ] && ! python3 -c 'import ensurepip' >/dev/null 2>&1 && command -v apt-get >/dev/null 2>&1; then
		say "installing python3-venv (the plugins' environment needs it)"
		$SUDO apt-get update -qq >/dev/null 2>&1 || true
		$SUDO apt-get install -y -qq python3-venv >/dev/null 2>&1 || say "warning: apt-get could not install python3-venv"
	fi
	say "creating the plugin environment in $STATE/venv"
	# --system-site-packages lets the Pi use the OS's picamera2/lgpio builds.
	$SUDO python3 -m venv --system-site-packages "$STATE/venv" || die "python3 -m venv failed (sudo apt install python3-venv)"
	NEW_VENV=1
fi
if [ "$OS" = linux ] && [ -n "$SVC_USER" ]; then
	[ "$MANAGED" = 1 ] || $SUDO chown "$SVC_USER": "$STATE"
	$SUDO chown -hR "$SVC_USER": "$STATE/plugins"
	if [ "$NEW_VENV" = 1 ]; then $SUDO chown -hR "$SVC_USER": "$STATE/venv"; fi
elif [ -z "$SVC_USER" ]; then
	# The service runs as root: its folders, its plugins and their environment are root's, whoever they belonged to before (an
	# account of a first install; the bundle's own numbers). In an update the updater has already done all but the new plugins.
	$SUDO chown -hR 0:0 "$STATE/plugins"
	if [ "$MANAGED" != 1 ]; then
		$SUDO chown 0:0 "$STATE"
		$SUDO chown -hR 0:0 "$CONF" "$STATE/venv"
	fi
fi
# An installed plugin environment is writable by its service user. The root updater must never execute it as root.
plugin_as_user() {
	if [ "$OS" = linux ] && [ -n "$SVC_USER" ]; then
		if [ -n "$SUDO" ]; then
			$SUDO -H -u "$SVC_USER" -- "$@"
		else
			runuser -u "$SVC_USER" -- "$@"
		fi
	else
		$SUDO "$@"
	fi
}
PIP="$STATE/venv/bin/pip"
if [ "$MANAGED" != 1 ]; then
	plugin_as_user "$PIP" install --quiet --upgrade pip >/dev/null 2>&1 || true
fi
logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/sdk" "$STATE/plugins/dryrun" "$STATE/plugins/relay"
# An update keeps the plugins this machine already runs current, flags or not (the options below install them too).
for p in $(configured_plugins "$CONF/config.json"); do
	case "$p" in
	computer) [ -n "$COMPUTER" ] || [ "$DESK_HOST" != 0 ] || { logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/computer[screen]" 2>/dev/null || logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/computer"; } ;;
	ai) [ "$AI" = 1 ] || logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/ai" ||
			{ [ "$MANAGED" != 1 ] || die "the configured ai plugin did not update"; say "warning: the ai plugin did not update"; } ;;
	adeept_adr036) [ "$MANAGED" != 1 ] || logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/adeept_adr036[pi]" ;;
	cozmo) [ "$MANAGED" != 1 ] || logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/cozmo[robot]" ;;
	ros2) [ "$MANAGED" != 1 ] || logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/ros2" ;;
	esac
done
# driver_setup: the plugin of $DRIVER into the venv, and its PLUGINS, KIND and VIDEO for the config. Run again when the
# owner chose another model on openvibe.bot/link than the one the bus suggested.
# Browser desks run chrome-headless-shell (Link v0.69: about 40% less memory than full Chrome headless, and three
# times quicker to start), Chrome for Testing's Linux x86-64 build. Each version is unpacked into a folder of its own
# under /opt/openvibe-link and the link chrome-headless-shell is moved onto it in one step, so a desk already running
# keeps the files it started with; a daily timer brings each Chrome stable release (its security fixes) within a day.
install_headless_shell() {
	say "installing chrome-headless-shell for browser desks (Chrome for Testing; a daily timer keeps it current)"
	$SUDO mkdir -p /usr/local/lib/openvibe-link
	$SUDO sh -c "cat > /usr/local/lib/openvibe-link/update-headless-shell && chmod 0755 /usr/local/lib/openvibe-link/update-headless-shell" <<'PY'
#!/usr/bin/env python3
"""chrome-headless-shell for OpenVibe Link's browser desks, kept current: Chrome for Testing's last-known-good Stable
build for Linux x86-64, unpacked into ROOT/chrome-headless-shell-<version>, then ROOT/chrome-headless-shell (a link)
moved onto it in one step. The two newest versions are kept, so a desk started on the one before keeps its files."""
import io, json, os, shutil, subprocess, sys, tempfile, urllib.request, zipfile

ROOT = os.environ.get("OPENVIBE_HEADLESS_SHELL_ROOT", "/opt/openvibe-link")
LINK = os.path.join(ROOT, "chrome-headless-shell")
LKG = "https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions-with-downloads.json"
FROM = "https://storage.googleapis.com/chrome-for-testing-public/"


def fetch(url, limit):
    with urllib.request.urlopen(url, timeout=300) as r:
        data = r.read(limit + 1)
    if len(data) > limit:
        sys.exit("too large: %s" % url)
    return data


def main():
    stable = json.loads(fetch(LKG, 4_000_000))["channels"]["Stable"]
    version = stable["version"]
    if not version.replace(".", "").isdigit():
        sys.exit("an unexpected version: %r" % version)
    url = next(d["url"] for d in stable["downloads"]["chrome-headless-shell"] if d["platform"] == "linux64")
    if not url.startswith(FROM):
        sys.exit("an unexpected download address: %s" % url)
    target = os.path.join(ROOT, "chrome-headless-shell-" + version)
    if os.path.realpath(LINK) == target and os.path.isfile(os.path.join(target, "chrome-headless-shell")):
        return
    os.makedirs(ROOT, mode=0o755, exist_ok=True)
    tmp = tempfile.mkdtemp(prefix=".chs-", dir=ROOT)
    try:
        with zipfile.ZipFile(io.BytesIO(fetch(url, 600_000_000))) as z:
            for info in z.infolist():
                parts = info.filename.split("/")
                if info.filename.startswith("/") or ".." in parts or parts[0] != "chrome-headless-shell-linux64":
                    sys.exit("an unexpected path in the archive: %s" % info.filename)
            z.extractall(tmp)
            for info in z.infolist():   # zipfile drops the modes: put the archive's back (the executables)
                mode = (info.external_attr >> 16) & 0o777
                if mode and not info.is_dir():
                    os.chmod(os.path.join(tmp, info.filename), mode & 0o755)
        unpacked = os.path.join(tmp, "chrome-headless-shell-linux64")
        os.chmod(unpacked, 0o755)
        subprocess.run([os.path.join(unpacked, "chrome-headless-shell"), "--version"], check=True, timeout=60,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        shutil.rmtree(target, ignore_errors=True)
        os.rename(unpacked, target)
        step = LINK + ".new"
        if os.path.lexists(step):
            os.unlink(step)
        os.symlink(os.path.basename(target), step)
        os.replace(step, LINK)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    kept = sorted((d for d in os.listdir(ROOT) if d.startswith("chrome-headless-shell-")),
                  key=lambda d: [int(x) for x in d.rsplit("-", 1)[1].split(".")])
    for old in kept[:-2]:
        shutil.rmtree(os.path.join(ROOT, old), ignore_errors=True)
    print("chrome-headless-shell %s" % version)


if __name__ == "__main__":
    main()
PY
	$SUDO sh -c "cat > /etc/systemd/system/openvibe-link-headless-shell.service" <<'EOF'
[Unit]
Description=Keep chrome-headless-shell current for OpenVibe Link's browser desks
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=/usr/local/lib/openvibe-link/update-headless-shell
EOF
	$SUDO sh -c "cat > /etc/systemd/system/openvibe-link-headless-shell.timer" <<'EOF'
[Unit]
Description=Keep chrome-headless-shell current for OpenVibe Link's browser desks, daily

[Timer]
OnCalendar=daily
RandomizedDelaySec=2h
Persistent=true

[Install]
WantedBy=timers.target
EOF
	$SUDO systemctl daemon-reload >/dev/null 2>&1
	$SUDO systemctl enable --now openvibe-link-headless-shell.timer >/dev/null 2>&1 ||
		say "warning: the daily chrome-headless-shell timer could not be turned on"
	$SUDO /usr/local/lib/openvibe-link/update-headless-shell >/dev/null 2>&1 ||
		say "warning: chrome-headless-shell could not be installed now: browser desks use Chrome until the timer installs it"
}

driver_setup() {
PLUGINS='[{"name": "dryrun"}]'
KIND=onboard
VIDEO='"source": "auto"'
case "$DRIVER" in
adeept|adeept-mecanum)
	[ $IS_PI = 1 ] || say "warning: this is not a Raspberry Pi; the Adeept plugin will report a hardware fault"
	logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/adeept_adr036[pi]"
	WHEELS=ordinary; [ "$DRIVER" = adeept-mecanum ] && WHEELS=mecanum
	PLUGINS="[{\"name\": \"adeept_adr036\", \"config\": {\"backend\": \"real\", \"wheels\": \"$WHEELS\"}}]"
	;;
cozmo)
	logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/cozmo[robot]"
	PLUGINS='[{"name": "cozmo"}]'
	KIND=bridge
	command -v espeak-ng >/dev/null 2>&1 || say "tip: install espeak-ng so Cozmo can speak (sudo apt install espeak-ng)"
	;;
ros2|ros2-holonomic)
	# A ROS 2 robot through rosbridge (plugins/ros2/README.md): no ROS 2 libraries are needed here, and the service
	# needs no sourced ROS environment. Topics, speeds and the rosbridge address are plugin config in config.json.
	logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/ros2"
	HOLO=false; [ "$DRIVER" = ros2-holonomic ] && HOLO=true
	PLUGINS="[{\"name\": \"ros2\", \"config\": {\"transport\": \"rosbridge\", \"rosbridge_url\": \"ws://127.0.0.1:9090\", \"holonomic\": $HOLO}}]"
	say "tip: on the robot, run a rosbridge server (ros2 launch rosbridge_server rosbridge_websocket_launch.xml) and set"
	say "     rosbridge_url, cmd_vel, max_linear and image_topic in $CONF/config.json if yours differ"
	;;
looi)
	# LOOI's camera is its phone, which streams on its own (docs/hardware-looi.md): the Link publishes no video.
	PLUGINS='[{"name": "looi"}]'
	KIND=bridge
	VIDEO='"source": "off"'
	if ! plugin_as_user "$STATE/venv/bin/python" -c 'import openvibe_looi' >/dev/null 2>&1; then
		say "the Generic LOOI driver is not in $STATE/venv yet: install it with \"$SUDO $PIP install <the driver>\", then"
		say "restart the Link's service. Until then the panel shows the plugin's fault and LOOI never moves."
	fi
	;;
esac
}
if [ "$MANAGED" = 1 ]; then
	# Role, credentials and service configuration remain as installed. No pairing,
	# user, host package, driver bootstrap, or other out-of-transaction changes.
	build_update_driver
	$SUDO install -m 0755 "$TMP/link-updater.py" /usr/local/lib/openvibe-link/update-link || die "could not install the verified updater"
	exit 0
fi
driver_setup
if [ -n "$COMPUTER" ]; then
	# The computer plugin, and Pillow for compact screen captures when pip can get it.
	logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/computer[screen]" 2>/dev/null || logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/computer"
	[ "$DRIVER" = none ] && VIDEO='"source": "off"'
fi
if [ "$DESK_HOST" = shared ]; then
	# What a sandboxed browser desk needs: a browser installed under /usr or /opt (never a snap, which cannot run in
	# the sandbox), fonts, and the sandbox's network tools (its egress is a veth the Link NATs).
	if command -v apt-get >/dev/null 2>&1; then
		say "installing what shared desks need (a browser, fonts, nftables, iproute2)"
		$SUDO apt-get install -y nftables iproute2 util-linux fonts-dejavu-core fonts-noto-color-emoji fonts-liberation >/dev/null 2>&1 ||
			say "warning: apt-get could not install nftables iproute2 util-linux and fonts; install them yourself"
		if [ "$DESKTOPS" = 1 ]; then
			# A lent desktop: its display, a window manager, input, screenshots and a terminal, all from /usr (the sandbox
			# sees the system's own paths only).
			say "installing what lent desktops need (Xvfb, openbox, xdotool, ImageMagick, xterm)"
			$SUDO apt-get install -y xvfb openbox xdotool imagemagick xterm >/dev/null 2>&1 ||
				say "warning: apt-get could not install xvfb openbox xdotool imagemagick xterm; install them yourself"
			# Its pictures are encoded by libjpeg-turbo, loaded at run time (Link v0.68; about eight times faster than the
			# built-in encoder, which runs where it is missing). The package is libturbojpeg0 on Debian and Ubuntu 26.04,
			# libturbojpeg on Ubuntu 24.04.
			$SUDO apt-get install -y libturbojpeg0 >/dev/null 2>&1 || $SUDO apt-get install -y libturbojpeg >/dev/null 2>&1 ||
				say "note: libjpeg-turbo is not installed; lent desktops' pictures use the slower built-in encoder"
		fi
		if [ ! -x /opt/google/chrome/chrome ] && [ "$(dpkg --print-architecture 2>/dev/null)" = amd64 ]; then
			say "installing Google Chrome (its .deb from dl.google.com)"
			if ! curl -fsSL -o "$TMP/chrome.deb" https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb ||
				! $SUDO apt-get install -y "$TMP/chrome.deb" >/dev/null 2>&1; then
				say "warning: could not install Google Chrome"
			fi
		elif [ ! -x /opt/google/chrome/chrome ]; then
			# No Chrome for Linux on ARM: Debian's Chromium is a .deb (Ubuntu's is a snap, which cannot run sandboxed).
			$SUDO apt-get install -y chromium >/dev/null 2>&1 ||
				say "warning: no Chromium .deb here (Ubuntu's is a snap): use Debian on an ARM desk host, or a Chromium build under /opt"
		fi
		if [ "$(dpkg --print-architecture 2>/dev/null)" = amd64 ]; then
			install_headless_shell
		fi
	else
		say "install Google Chrome (or a Chromium that is not a snap), fonts, nftables and iproute2: shared desks need them"
	fi
	if [ "$(cat /proc/sys/net/ipv4/ip_forward 2>/dev/null || echo 0)" != 1 ]; then
		say "turning on IPv4 forwarding (the sandbox NATs each desk's own network; /etc/sysctl.d/90-openvibe-link-worker.conf)"
		$SUDO sh -c "printf 'net.ipv4.ip_forward = 1\n' > /etc/sysctl.d/90-openvibe-link-worker.conf"
		$SUDO sysctl -q -p /etc/sysctl.d/90-openvibe-link-worker.conf || say "warning: could not turn IPv4 forwarding on"
	fi
elif [ "$DESK_HOST" = 1 ]; then
	# What a desk needs: a display (Xvfb), a window manager, its own D-Bus, input (xdotool), screenshots (ImageMagick),
	# fonts, and a Chromium-family browser.
	if command -v apt-get >/dev/null 2>&1; then
		say "installing what desks need (Xvfb, openbox, D-Bus, xdotool, ImageMagick, fonts, Chromium)"
		$SUDO apt-get install -y xvfb openbox dbus-x11 xdotool imagemagick fonts-dejavu-core fonts-noto-color-emoji >/dev/null 2>&1 ||
			say "warning: apt-get could not install every desk tool; install xvfb openbox dbus-x11 xdotool imagemagick yourself"
		if ! command -v chromium >/dev/null 2>&1 && ! command -v chromium-browser >/dev/null 2>&1 && ! command -v google-chrome >/dev/null 2>&1; then
			$SUDO apt-get install -y chromium >/dev/null 2>&1 || say "tip: no Chromium package here: install Google Chrome (a .deb from google.com/chrome) for the desks' browser"
		fi
	else
		say "install Xvfb, openbox, D-Bus, xdotool, ImageMagick and Chromium with your package manager: desks need them"
	fi
fi
if [ ! -f "$CONF/config.json" ]; then
	$SUDO sh -c "umask 077; cat > '$CONF/config.json'" <<EOF
{
  "server": "${OPENVIBE_SERVER:-https://openvibe.bot}",
  "device_kind": "$KIND",
  "plugins": $PLUGINS,
  "video": {$VIDEO}
}
EOF
	say "wrote $CONF/config.json"
else
	say "keeping the existing $CONF/config.json"
	# The one command sets up the robot it found: the driver's plugins, kind and video replace the old ones.
	[ "$CLAIM" = 0 ] || set_driver_config "$CONF/config.json"
fi
if [ "$DESK_HOST" = shared ]; then
	if ! id openvibe-job >/dev/null 2>&1; then
		$SUDO useradd --system --no-create-home --shell /usr/sbin/nologin --user-group openvibe-job 2>/dev/null ||
			$SUDO adduser --system --no-create-home --shell /usr/sbin/nologin --group openvibe-job
	fi
	# The worker is on (no functions: no jobs are offered) so the Link sets up its cgroup before any desk starts, and
	# its sandbox, run_as and egress are the desks'.
	write_worker_config "$CONF/config.json" "$(id -u openvibe-job)" "$(id -g openvibe-job)"
	write_computer_config "$CONF/config.json" "$COMPUTER" "$COMPUTER_HOME" "$DESK_LENDS"
	mem_kb=$(awk '/^MemTotal:/ {print $2}' /proc/meminfo 2>/dev/null || echo 0)
	# A browser desk counts as half a desk against max_desks and may use 1 GiB: keep 1 GiB for the system.
	desks=$(( (mem_kb / 1048576 - 1) / 2 )); [ "$desks" -ge 1 ] || desks=1; [ "$desks" -le 10 ] || desks=10
	$SUDO python3 - "$CONF/config.json" "$desks" <<'PY'
import json, os, sys
path, desks = sys.argv[1], int(sys.argv[2])
conf = json.load(open(path))
for p in conf.get('plugins') or []:
    if p.get('name') == 'computer':
        p.setdefault('config', {}).setdefault('max_desks', desks)
old = os.umask(0o077)
with open(path + '.tmp', 'w') as f:
    json.dump(conf, f, indent=2)
    f.write('\n')
os.umask(old)
os.replace(path + '.tmp', path)
PY
	say "this machine is a shared desk host: up to $((desks * 2)) browser desks at once for other people's agents, each"
	say "in its own sandbox (1 GiB, one core, the public internet only); nothing of this machine is offered to them"
	say "(desk_memory_mb, desk_cpu_millis and max_desks in $CONF/config.json change it)."
elif [ "$DESK_HOST" = 1 ]; then
	write_computer_config "$CONF/config.json" "$COMPUTER" "$COMPUTER_HOME" 1
	mem_kb=$(awk '/^MemTotal:/ {print $2}' /proc/meminfo 2>/dev/null || echo 0)
	desks=$(( mem_kb / 2097152 )); [ "$desks" -ge 1 ] || desks=1; [ "$desks" -le 8 ] || desks=8
	say "this machine is a desk host: up to $desks desks at once for your agents, each its own screen, browser and files"
	say "(max_desks in $CONF/config.json changes it). On https://openvibe.link/machines turn on \"Let my agent use this"
	say "computer\" for it: your agents' tasks then each get a desk of their own here."
elif [ -n "$COMPUTER" ]; then
	write_computer_config "$CONF/config.json" "$COMPUTER" "$COMPUTER_HOME"
	say "the computer plugin is on at level $COMPUTER for $SVC_USER (folder $COMPUTER_HOME); change it in $CONF/config.json"
	# The tray starts when they sign in: what waits for approval with Approve and Deny, the stop and resume.
	had_config=0
	[ -d "$COMPUTER_HOME/.config" ] && had_config=1
	if XDG_CONFIG_HOME="$COMPUTER_HOME/.config" "$BIN_DIR/openvibe-link" tray --autostart on >/dev/null 2>&1; then
		if [ "$(id -u)" = 0 ]; then
			[ "$had_config" = 1 ] || chown "$SVC_USER": "$COMPUTER_HOME/.config" 2>/dev/null || true
			chown "$SVC_USER": "$COMPUTER_HOME/.config/autostart" "$COMPUTER_HOME/.config/autostart/openvibe-link-tray.desktop" 2>/dev/null || true
		fi
		say "the tray starts when $SVC_USER signs in (openvibe-link tray; openvibe-link tray --autostart off removes it)"
	fi
fi

# ---- your own models (--ai): the ai plugin, and which model server answers now ----
if [ "$AI" = 1 ]; then
	# The plugin's own package (it was configured but never installed: "No module named openvibe_ai", 2026-11-12).
	logged plugin_as_user "$PIP" install --quiet "$STATE/plugins/ai" || die "the ai plugin did not install into $STATE/venv"
	write_ai_config "$CONF/config.json" ${AI_ENDPOINT:+"$AI_ENDPOINT"}
	found="$(ai_found ${AI_ENDPOINT:+"$AI_ENDPOINT"})"
	if [ -n "$found" ]; then
		say "your own models: found $found"
	else
		say "your own models: no model server answers yet. Install one (Ollama: https://ollama.com, then: ollama pull llama3.1:8b),"
		say "  or start LM Studio's or llama.cpp's server; the Link finds it on its usual port (--ai-endpoint URL for another)."
	fi
	say "on https://openvibe.link/machines turn on \"Let my AI use this computer's models\" for this machine: OpenVibe then"
	say "  asks them for your own work only (your Vibe, your AI members), and nobody else's."
fi

# ---- the job worker (--worker): the job user, the egress tools, the Codes job runner, the worker config ----
if [ "$WORKER" = 1 ]; then
	PLAN_PATHS_FILE=""
	if [ "$PLAN_LOGINS" = 1 ]; then
		PLAN_PATHS_FILE="$TMP/plan-logins"
		say "plan logins: the coding tools' own login files (their content is never read, copied or printed):"
		plan_logins_scan "$PLAN_HOME" "$PLAN_PATHS_FILE"
	fi
	if ! id openvibe-job >/dev/null 2>&1; then
		$SUDO useradd --system --no-create-home --shell /usr/sbin/nologin --user-group openvibe-job 2>/dev/null ||
			$SUDO adduser --system --no-create-home --shell /usr/sbin/nologin --group openvibe-job
	fi
	JOB_UID="$(id -u openvibe-job)"
	JOB_GID="$(id -g openvibe-job)"
	missing=""
	for tool in nft ip nsenter; do command -v "$tool" >/dev/null 2>&1 || missing="$missing $tool"; done
	if [ -n "$missing" ] && command -v apt-get >/dev/null 2>&1; then
		say "installing what the worker's network sandbox needs:$missing"
		$SUDO apt-get install -y nftables iproute2 util-linux >/dev/null 2>&1 || say "warning: apt-get could not install nftables iproute2 util-linux"
	fi
	for tool in nft ip nsenter; do command -v "$tool" >/dev/null 2>&1 || say "warning: $tool is missing: jobs that need the internet are refused until it is installed"; done
	if [ "$(cat /proc/sys/net/ipv4/ip_forward 2>/dev/null || echo 0)" != 1 ]; then
		say "turning on IPv4 forwarding (the worker NATs each job's own network; /etc/sysctl.d/90-openvibe-link-worker.conf)"
		$SUDO sh -c "printf 'net.ipv4.ip_forward = 1\n' > /etc/sysctl.d/90-openvibe-link-worker.conf"
		$SUDO sysctl -q -p /etc/sysctl.d/90-openvibe-link-worker.conf || say "warning: could not turn IPv4 forwarding on"
	fi
	NODEJS=""
	for candidate in /usr/bin/node /usr/local/bin/node; do
		if [ -x "$candidate" ] && [ "$("$candidate" -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)" -ge 20 ]; then NODEJS="$candidate"; break; fi
	done
	if [ -n "$NODEJS" ]; then
		_codes_have="$("$NODEJS" -p "require('$CODES_DIR/node_modules/openvibe-codes/package.json').version" 2>/dev/null || true)"
		_codes_want="${CODES_VERSION#v}"
		if [ -n "$_codes_have" ] && [ "$(printf '%s\n%s\n' "$_codes_want" "$_codes_have" | sort -V | tail -n 1)" = "$_codes_have" ]; then
			say "keeping the OpenVibe.Codes job runner $_codes_have in $CODES_DIR (not older than $CODES_VERSION)"
		else
			say "adding the OpenVibe.Codes job runner $CODES_VERSION in $CODES_DIR"
			$SUDO mkdir -p "$CODES_DIR"
			$SUDO "$(dirname "$NODEJS")/npm" install --prefix "$CODES_DIR" --omit=dev --no-audit --no-fund --no-save --loglevel=error \
				"https://codeload.github.com/OpenVibers/OpenVibe.Codes/tar.gz/refs/tags/$CODES_VERSION" >/dev/null ||
				die "could not install OpenVibe.Codes $CODES_VERSION into $CODES_DIR"
		fi
		say "adding act $ACT_VERSION for check jobs (GitHub Actions workflow jobs, run in the job sandbox)"
		act_tgz="$TMP/act.tar.gz"
		if { if command -v curl >/dev/null 2>&1; then curl -fsSL --retry 3 -o "$act_tgz" \
				"https://github.com/nektos/act/releases/download/v$ACT_VERSION/act_Linux_x86_64.tar.gz"
			else wget -q -O "$act_tgz" "https://github.com/nektos/act/releases/download/v$ACT_VERSION/act_Linux_x86_64.tar.gz"; fi; } &&
			[ "$(uname -m)" = x86_64 ] &&
			( cd "$TMP" && printf '%s  act.tar.gz\n' "$ACT_SHA256" > act.sum &&
			  if command -v sha256sum >/dev/null 2>&1; then sha256sum -c act.sum >/dev/null; else shasum -a 256 -c act.sum >/dev/null; fi ) &&
			tar -xzf "$act_tgz" -C "$TMP" act; then
			$SUDO install -m 0755 "$TMP/act" "$CODES_DIR/act"
		else
			say "act was not added here (no x86-64, no download or a checksum mismatch): each check job fetches and checks it itself"
		fi
		$SUDO chown -R root:root "$CODES_DIR"
		$SUDO chmod -R go-w "$CODES_DIR"
		$SUDO touch "$CONF/config.json"
		write_worker_config "$CONF/config.json" "$JOB_UID" "$JOB_GID" "$NODEJS" "$CODES_DIR"
	else
		say "no Node.js 20+ installed system-wide (/usr/bin/node or /usr/local/bin/node): the worker is on, but the coding"
		say "job runner is not. Install Node.js 22 (https://nodejs.org) and run this installer again with --worker."
		$SUDO touch "$CONF/config.json"
		write_worker_config "$CONF/config.json" "$JOB_UID" "$JOB_GID"
	fi
	if [ "$PLAN_LOGINS" = 1 ]; then
		write_plan_logins "$CONF/config.json" "$PLAN_PATHS_FILE"
		plan_logins_service_home "$PLAN_HOME"
		_named="$(wc -l < "$PLAN_PATHS_FILE" | tr -d ' ')"
		if [ "$_named" -gt 0 ]; then
			say "plan logins: $_named named for your jobs; each job sees them read-only, only while it runs"
		else
			say "plan logins: none named yet: sign in to the coding tools you use with their own login, then run this installer"
			say "  again with --plan-logins (Claude Code: claude; Codex: codex login; OpenCode: opencode auth login; Command Code: cmd login; Muse Code: muse login)"
		fi
		if [ "$_named" -lt 5 ]; then
			say "  the line above each skipped tool has its own login command; run it, then run this installer again with --plan-logins"
		fi
	fi
	say "the job worker is on: jobs run as openvibe-job in the worker's sandbox, with public egress"
	say "add your agent keys (DEEPSEEK_API_KEY, ANTHROPIC_API_KEY, OPENAI_API_KEY, and GITHUB_TOKEN to push branches) to"
	say "  worker.functions[openvibe-codes].env in $CONF/config.json, and install agent CLIs system-wide"
	say "  (sudo npm install -g @anthropic-ai/claude-code @openai/codex; Muse Code: curl -fsSL https://dev.meta.ai/install.sh | sh,"
	say "  then muse login), then: sudo systemctl restart openvibe-link"
fi

# ---- the Adeept kit's stock server: never run it (fixed admin:123456 login on 0.0.0.0:8888, MJPEG on :5000) ----
disable_stock_server

# ---- service ----
if [ "$SERVICE" = 1 ]; then
	# An upgrade rewrites the service definition (this version's adds Delegate=yes, which the worker needs): the
	# service manager refuses to install over an existing one. Config and credential are kept.
	$SUDO "$BIN_DIR/openvibe-link" uninstall >/dev/null 2>&1 || true
	if [ -n "$SVC_USER" ]; then
		$SUDO "$BIN_DIR/openvibe-link" install --user "$SVC_USER" >/dev/null 2>&1 || $SUDO "$BIN_DIR/openvibe-link" install --user "$SVC_USER"
	else
		$SUDO "$BIN_DIR/openvibe-link" install >/dev/null 2>&1 || $SUDO "$BIN_DIR/openvibe-link" install
	fi
	say "service installed and started"
fi

# ---- the one command: the owner approves the code on openvibe.bot/link, then this machine pairs at once ----
if [ "$CLAIM" = 1 ]; then
	if $SUDO "$BIN_DIR/openvibe-link" status --json 2>/dev/null | grep -q '"paired":true'; then
		say "already paired; keeping it (to make it a new robot: sudo openvibe-link pair --force <CODE> with a code from openvibe.bot)"
		CLAIM=0
	else
		claim_robot || die "not paired: nothing was added on openvibe.bot"
		if [ "$CLAIM_DRIVER" != "$DRIVER" ]; then
			say "setting up the driver for the model you chose: $CLAIM_DRIVER"
			DRIVER="$CLAIM_DRIVER"
			driver_setup
			set_driver_config "$CONF/config.json"
		fi
	fi
fi

# ---- pair ----
# PAIRED: whether this machine is added to OpenVibe once this step is done (what the restream step says it waits for).
PAIRED=1
if [ -n "$CODE" ]; then
	if $SUDO "$BIN_DIR/openvibe-link" status --json 2>/dev/null | grep -q '"paired":true'; then
		tell "already paired; keeping the credential (to pair again: sudo openvibe-link pair --force <CODE>, adding --network <URL> --pairing <pair_…> for a Network pairing)"
	elif [ "$QUIET" = 1 ]; then
		# pair's own lines (the credential's file, the binding) go to the log; a failure shows them.
		pair_with logged $SUDO "$BIN_DIR/openvibe-link" || { cat "$INSTALL_LOG" >&2; die "not paired"; }
		tell "paired with OpenVibe as ${NAME:-$(uname -n)}"
	else
		pair_with $SUDO "$BIN_DIR/openvibe-link"
	fi
elif $SUDO "$BIN_DIR/openvibe-link" status --json 2>/dev/null | grep -q '"paired":true'; then
	# An update of a paired machine (no code given): it keeps its pairing, and says so (11-12: an update said "not
	# paired yet" on a machine that was).
	tell "paired already; the update keeps it"
elif [ "$RESTREAM" = 1 ]; then
	# The page's command carries --network, --pairing and --code; run again with --restream, it pairs and keeps the rest.
	PAIRED=0
	tell "not paired yet: add this machine on openvibe.bot/machines and run the command shown there with --restream added"
else
	PAIRED=0
	tell "not paired yet: get a code on openvibe.link/pair (a computer) or openvibe.bot (a robot) and run: sudo openvibe-link pair <CODE>"
fi

# ---- keeping itself current (Link v0.78) ----
# The owner, 11-17: Link does it, nobody logs in to a machine. Every six hours (and an hour after boot) a timer looks at
# the latest release; when it is newer and nothing is running here (no job, no live screen, no desk stream), it checks
# its release payload against SHA256SUMS before a transactional update that keeps the existing pairing and role.
# --no-auto-update (or OPENVIBE_LINK_AUTO_UPDATE=0) stops new updates; the private timer still recovers interrupted ones.
if [ "$SERVICE" = 1 ] && [ -z "$LOCAL" ] && [ "$(uname -s)" = Linux ] && command -v systemctl >/dev/null 2>&1 && command -v python3 >/dev/null 2>&1; then
	build_update_driver
	$SUDO install -m 0755 "$TMP/link-updater.py" /usr/local/lib/openvibe-link/update-link || die "could not install the verified updater"
	# Save inputs and update policy through the lock holder, not through a second writer.
	python3 -I -c 'import json,sys; print(json.dumps({"args":sys.argv[1],"policy":sys.argv[2]}))' "$SAVED_ARGS" "$UPDATE_POLICY" >&9
	cat > "$TMP/link-update.service" <<'EOF'
[Unit]
Description=Keep OpenVibe Link current
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=/usr/local/lib/openvibe-link/update-link
EOF
	cat > "$TMP/link-update.timer" <<'EOF'
[Unit]
Description=Keep OpenVibe Link current, every six hours

[Timer]
OnBootSec=1h
OnUnitActiveSec=6h
RandomizedDelaySec=30m
Persistent=true

[Install]
WantedBy=timers.target
EOF
	$SUDO install -m 0644 "$TMP/link-update.service" /etc/systemd/system/openvibe-link-update.service || die "could not install the updater service"
	$SUDO install -m 0644 "$TMP/link-update.timer" /etc/systemd/system/openvibe-link-update.timer || die "could not install the updater timer"
	$SUDO systemctl daemon-reload >/dev/null 2>&1
	# Keep recovery runnable even with ordinary automatic updates off.
	if $SUDO systemctl enable --now openvibe-link-update.timer >/dev/null 2>&1; then
		if [ "$AUTO_UPDATE" = 0 ]; then
			say "automatic updates are off (--no-auto-update); the timer only checks unfinished recovery"
		else
			say "the timer handles recovery and respects your saved automatic update setting"
		fi
	else
		say "warning: the recovery and update timer could not be turned on"
	fi
	exec 9>&-
	wait "$guard" || die "could not save update preferences"
fi

# ---- the one command: is it driving and streaming? ----
if [ "$CLAIM" = 1 ] && [ "$SERVICE" = 1 ]; then
	say "checking the link, the driver and the camera (up to a minute)"
	_status="" _i=0
	while [ "$_i" -lt 30 ]; do
		_status="$($SUDO "$BIN_DIR/openvibe-link" status --json 2>/dev/null || true)"
		if printf '%s' "$_status" | grep -q '"connected":true' && printf '%s' "$_status" | grep -q '"state":"live"'; then break; fi
		_i=$((_i + 1))
		sleep 2
	done
	printf '%s' "$_status" | python3 -c '
import json, sys
try:
    s = json.load(sys.stdin)
except ValueError:
    sys.exit("openvibe-link: the service did not answer: sudo journalctl -u openvibe-link -n 50")
link = s.get("link") or {}
print("  link     " + ("connected" if link.get("connected") else "not connected" + (": " + link["last_error"] if link.get("last_error") else "")))
for p in s.get("plugins") or []:
    fault = p.get("fault") or {}
    print("  driver   %s: %s" % (p.get("name"), p.get("state") + (" (" + (fault.get("message") or fault.get("code") or "") + ")" if fault else "")))
v = s.get("video") or {}
print("  camera   %s%s" % (v.get("state") or "off", (" (" + v["last_error"] + ")") if v.get("last_error") else (" from " + v["source"] if v.get("source") else "")))
' || true
	say "drive it: ${PANEL_URL:-https://openvibe.bot/robots}"
	[ "${LIVE:-0}" = 0 ] || say "its camera is on your OpenVibe.Live channel while it streams"
fi

# ---- restream: ffmpeg (from this system's package manager when it is missing), then "Send my streams from this machine" ----
# --restream is the person's own yes in their own command: it turns on "Send my streams from this machine".
if [ "$RESTREAM" = 1 ]; then
	ffmpeg_get
	if $SUDO "$BIN_DIR/openvibe-link" restream on >/dev/null; then
		if [ "$PAIRED" = 0 ]; then
			tell "restream is on. It waits for this machine to be paired (the line above). Link tries again every minute."
		elif command -v ffmpeg >/dev/null 2>&1; then
			tell "restream is on: Link's service sends your streams to the places you chose \"My machine\" for on OpenVibe"
		else
			tell "restream is on. It waits for ffmpeg: $_hint. Link tries again every minute."
		fi
		tell "how many places this machine carries: the upload test in Link's panel, or: sudo openvibe-link restream test"
		tell "stop restreaming: sudo openvibe-link restream off"
	else
		tell "restream could not be turned on here; turn it on with: sudo openvibe-link restream on"
	fi
fi

if [ "$QUIET" = 1 ]; then
	tell "remove Link: sudo openvibe-link uninstall, then the rest as $REPO_URL/blob/main/docs/install.md#uninstall says"
else
	say "done. Check it with: sudo openvibe-link status   Stop everything with: sudo openvibe-link stop"
	say "first run: sudo openvibe-link   (checks the link and reports this machine's first job on openvibe.link/machines)"
fi
