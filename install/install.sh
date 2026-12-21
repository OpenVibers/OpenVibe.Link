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
#   --no-service     install and pair, but do not install the service.
#   --no-claim       with no robot and no code: install without pairing (no code is asked for on openvibe.bot).
#   --setup KEY      the osk_… setup key from card files made on openvibe.bot/setup/sd-card (or OPENVIBE_SETUP_KEY):
#                    the claim is approved by the key, with no code to enter. Used on its own.
#   --local DIR      install from DIR (openvibe-link-<os>-<arch> and openvibe-link-plugins.tar.gz) instead of
#                    downloading.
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
	echo "                  [--computer observe|ask|trusted|full] [--desk-host [--shared [--desktops]]] [--ai] [--ai-endpoint URL]"
	echo "                  [--no-service] [--no-claim] [--setup osk_…]"
	echo "                  [--local DIR] [--version TAG] [--no-auto-update]"
	echo "  curl -fsSL https://openvibe.link/install | sh      (finds the kit, then shows a code to approve on openvibe.bot/link)"
	echo "  curl -fsSL https://openvibe.link/install | sh -s -- --robot rob_… --code ABCD-1234 --driver adeept"
	echo "  curl -fsSL https://openvibe.link/install | sh -s -- --network https://openvibe.network --pairing pair_… --code ABCD-1234"
	echo "  curl -fsSL https://openvibe.link/install | sh -s -- --network https://openvibe.network --pairing pair_… --code ABCD-1234 --plan-logins"
}
say() { printf '%s\n' "openvibe-link: $*"; }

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
	--no-auto-update) AUTO_UPDATE=0; shift ;;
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
# No robot, no code, no Network pairing, not a worker, a computer or a model machine: the one command (openvibe.bot/link,
# see the top).
CLAIM=0
if [ "$CLAIM_OK" = 1 ] && [ -z "$CODE$ROBOT_ID$NETWORK$PAIRING" ] && [ "$WORKER" = 0 ] && [ -z "$COMPUTER" ] && [ "$AI" = 0 ]; then CLAIM=1; fi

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
if [ "$CLAIM" = 1 ] || [ "$DRIVER" = adeept ] || [ "$DRIVER" = adeept-mecanum ]; then pi_prepare; fi
[ "$CLAIM" = 0 ] || detect_kit

# ---- download ----
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
BIN_NAME="openvibe-link-$OS-$ARCH"
if [ -n "$LOCAL" ]; then
	cp "$LOCAL/$BIN_NAME" "$TMP/$BIN_NAME" || die "$LOCAL/$BIN_NAME not found"
	cp "$LOCAL/openvibe-link-plugins.tar.gz" "$TMP/" || die "$LOCAL/openvibe-link-plugins.tar.gz not found"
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
	( cd "$TMP"
	  grep -E " ($BIN_NAME|openvibe-link-plugins\.tar\.gz)\$" SHA256SUMS > sums || die "no checksums for $BIN_NAME"
	  if command -v sha256sum >/dev/null 2>&1; then sha256sum -c sums >/dev/null
	  else shasum -a 256 -c sums >/dev/null; fi ) || die "checksum mismatch: refusing to install"
fi

# ---- binary ----
$SUDO install -m 0755 "$TMP/$BIN_NAME" "$BIN_DIR/openvibe-link"
say "installed $BIN_DIR/openvibe-link ($("$BIN_DIR/openvibe-link" version))"

# ---- ov-desk (Linux): the lent desktop's Rust helper, the computer plugin's first choice ----
# Optional: a release without it (before v0.74) or a failed check leaves the Go helper (`openvibe-link desk-display`).
if [ "$OS" = linux ] && { [ "$ARCH" = amd64 ] || [ "$ARCH" = arm64 ]; }; then
	DESK_NAME="ov-desk-linux-$ARCH"
	desk_ok=""
	if [ -n "$LOCAL" ]; then
		[ -s "$LOCAL/$DESK_NAME" ] && cp "$LOCAL/$DESK_NAME" "$TMP/$DESK_NAME" && desk_ok=1
	elif fetch "$BASE/$DESK_NAME" "$TMP/$DESK_NAME" 2>/dev/null; then
		( cd "$TMP"
		  grep -E " $DESK_NAME\$" SHA256SUMS > desk-sums &&
		  if command -v sha256sum >/dev/null 2>&1; then sha256sum -c desk-sums >/dev/null; else shasum -a 256 -c desk-sums >/dev/null; fi ) && desk_ok=1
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
if [ "$DESK_HOST" = shared ]; then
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

# ---- plugins and their Python environment ----
command -v python3 >/dev/null 2>&1 || die "python3 is needed for the plugins (sudo apt install python3 python3-venv)"
$SUDO rm -rf "$STATE/plugins"
$SUDO mkdir -p "$STATE/plugins"
$SUDO tar -xzf "$TMP/openvibe-link-plugins.tar.gz" -C "$STATE/plugins"
if [ ! -x "$STATE/venv/bin/python" ]; then
	# A fresh Ubuntu or Debian server (a rented VPS) has python3 without venv: add it rather than stop (12-05, a TierHive
	# Ubuntu 24.04 VPS stopped here).
	if ! python3 -c 'import ensurepip' >/dev/null 2>&1 && command -v apt-get >/dev/null 2>&1; then
		say "installing python3-venv (the plugins' environment needs it)"
		$SUDO apt-get update -qq >/dev/null 2>&1 || true
		$SUDO apt-get install -y -qq python3-venv >/dev/null 2>&1 || say "warning: apt-get could not install python3-venv"
	fi
	say "creating the plugin environment in $STATE/venv"
	# --system-site-packages lets the Pi use the OS's picamera2/lgpio builds.
	$SUDO python3 -m venv --system-site-packages "$STATE/venv" || die "python3 -m venv failed (sudo apt install python3-venv)"
fi
PIP="$STATE/venv/bin/pip"
$SUDO "$PIP" install --quiet --upgrade pip >/dev/null 2>&1 || true
$SUDO "$PIP" install --quiet "$STATE/plugins/sdk" "$STATE/plugins/dryrun" "$STATE/plugins/relay"
# An update keeps the plugins this machine already runs current, flags or not (the options below install them too).
for p in $(configured_plugins "$CONF/config.json"); do
	case "$p" in
	computer) [ -n "$COMPUTER" ] || [ "$DESK_HOST" != 0 ] || { $SUDO "$PIP" install --quiet "$STATE/plugins/computer[screen]" 2>/dev/null || $SUDO "$PIP" install --quiet "$STATE/plugins/computer"; } ;;
	ai) [ "$AI" = 1 ] || $SUDO "$PIP" install --quiet "$STATE/plugins/ai" || say "warning: the ai plugin did not update" ;;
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
	$SUDO "$PIP" install --quiet "$STATE/plugins/adeept_adr036[pi]"
	WHEELS=ordinary; [ "$DRIVER" = adeept-mecanum ] && WHEELS=mecanum
	PLUGINS="[{\"name\": \"adeept_adr036\", \"config\": {\"backend\": \"real\", \"wheels\": \"$WHEELS\"}}]"
	;;
cozmo)
	$SUDO "$PIP" install --quiet "$STATE/plugins/cozmo[robot]"
	PLUGINS='[{"name": "cozmo"}]'
	KIND=bridge
	command -v espeak-ng >/dev/null 2>&1 || say "tip: install espeak-ng so Cozmo can speak (sudo apt install espeak-ng)"
	;;
ros2|ros2-holonomic)
	# A ROS 2 robot through rosbridge (plugins/ros2/README.md): no ROS 2 libraries are needed here, and the service
	# needs no sourced ROS environment. Topics, speeds and the rosbridge address are plugin config in config.json.
	$SUDO "$PIP" install --quiet "$STATE/plugins/ros2"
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
	if ! "$STATE/venv/bin/python" -c 'import openvibe_looi' >/dev/null 2>&1; then
		say "the Generic LOOI driver is not in $STATE/venv yet: install it with \"$SUDO $PIP install <the driver>\", then"
		say "restart the Link's service. Until then the panel shows the plugin's fault and LOOI never moves."
	fi
	;;
esac
}
driver_setup
if [ -n "$COMPUTER" ]; then
	# The computer plugin, and Pillow for compact screen captures when pip can get it.
	$SUDO "$PIP" install --quiet "$STATE/plugins/computer[screen]" 2>/dev/null || $SUDO "$PIP" install --quiet "$STATE/plugins/computer"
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
	$SUDO "$PIP" install --quiet "$STATE/plugins/ai" || die "the ai plugin did not install into $STATE/venv"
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
if [ -n "$CODE" ]; then
	if $SUDO "$BIN_DIR/openvibe-link" status --json 2>/dev/null | grep -q '"paired":true'; then
		say "already paired; keeping the credential (to pair again: sudo openvibe-link pair --force <CODE>, adding --network <URL> --pairing <pair_…> for a Network pairing)"
	else
		pair_with $SUDO "$BIN_DIR/openvibe-link"
	fi
elif $SUDO "$BIN_DIR/openvibe-link" status --json 2>/dev/null | grep -q '"paired":true'; then
	# An update of a paired machine (no code given): it keeps its pairing, and says so (11-12: an update said "not
	# paired yet" on a machine that was).
	say "paired already; the update keeps it"
else
	say "not paired yet: get a code on openvibe.link/pair (a computer) or openvibe.bot (a robot) and run: sudo openvibe-link pair <CODE>"
fi

# ---- keeping itself current (Link v0.78) ----
# The owner, 11-17: Link does it, nobody logs in to a machine. Every six hours (and an hour after boot) a timer looks at
# the latest release; when it is newer and nothing is running here (no job, no live screen, no desk stream), it checks
# that release's install.sh against its SHA256SUMS and runs it with the flags saved above, which keeps the pairing.
# --no-auto-update (or OPENVIBE_LINK_AUTO_UPDATE=0) turns it off; /etc/openvibe-link/no-auto-update says so.
if [ "$SERVICE" = 1 ] && [ -z "$LOCAL" ] && [ "$(uname -s)" = Linux ] && command -v systemctl >/dev/null 2>&1 && command -v python3 >/dev/null 2>&1; then
	$SUDO mkdir -p /etc/openvibe-link /usr/local/lib/openvibe-link
	$SUDO mkdir -p /var/lib/openvibe-link-update
	$SUDO chown root:root /var/lib/openvibe-link-update
	$SUDO chmod 700 /var/lib/openvibe-link-update
	if [ "$AUTO_UPDATE" = 0 ]; then
		$SUDO touch /etc/openvibe-link/no-auto-update
		$SUDO systemctl disable --now openvibe-link-update.timer >/dev/null 2>&1 || true
		say "automatic updates are off (--no-auto-update): run this installer again to update"
	else
		$SUDO rm -f /etc/openvibe-link/no-auto-update
		printf '%s\n' "$SAVED_ARGS" | $SUDO sh -c 'umask 077; cat > /etc/openvibe-link/install-args'
		$SUDO sh -c "cat > /usr/local/lib/openvibe-link/update-link && chmod 0755 /usr/local/lib/openvibe-link/update-link" <<'PY'
#!/usr/bin/env python3
"""OpenVibe Link, kept current (Link v0.78). When the latest release is newer than this machine's Link and nothing is
running here, that release's install.sh is checked against its SHA256SUMS and run with the flags the machine was
installed with (/etc/openvibe-link/install-args), which keeps its pairing. The swap is staged: the release is
downloaded beside a phase file written to disk, the binary and databases are copied first, and a failed or
interrupted install rolls both back on the next look. Prints one line saying what it did."""
import hashlib, json, os, re, shlex, shutil, subprocess, sys, time, urllib.request

REPO = os.environ.get("OPENVIBE_LINK_REPO", "https://github.com/OpenVibers/OpenVibe.Link")
ARGS = os.environ.get("OPENVIBE_LINK_INSTALL_ARGS", "/etc/openvibe-link/install-args")
OFF = os.environ.get("OPENVIBE_LINK_NO_AUTO_UPDATE", "/etc/openvibe-link/no-auto-update")
# Stage and rollback data live in root-only storage: the service account owns STATE_DIR, so anything precious
# under it would be writable by the very account the verified installer must never trust.
UPDATE_DIR = os.environ.get("OPENVIBE_LINK_UPDATE_DIR", "/var/lib/openvibe-link-update")
STATE_DIR = os.environ.get("OPENVIBE_LINK_STATE", "/var/lib/openvibe-link")
CONF_DIR = os.environ.get("OPENVIBE_LINK_CONF", "/etc/openvibe-link")
UNITS_DIR = os.environ.get("OPENVIBE_LINK_UNITS", "/etc/systemd/system")
ACTIVATION_WAIT = float(os.environ.get("OPENVIBE_LINK_ACTIVATION_WAIT", "30"))
UNITS = ("openvibe-link.service", "openvibe-link-update.service", "openvibe-link-update.timer")
# A busy machine is watched for an idle moment instead of skipped (12-10: ov-node-01 runs ~400 CI jobs an hour, so it
# was never idle at the one look every six hours and stayed on an old Link). Every STEP seconds for up to WAIT.
WAIT = float(os.environ.get("OPENVIBE_LINK_UPDATE_WAIT", "5400"))
STEP = max(0.05, float(os.environ.get("OPENVIBE_LINK_UPDATE_STEP", "20")))
SEMVER = re.compile(r"(\d+)\.(\d+)\.(\d+)")


def run(argv, timeout=30):
    return subprocess.run(argv, capture_output=True, text=True, timeout=timeout)


def installed():
    try:
        out = run(["openvibe-link", "--version"]).stdout or ""
    except (OSError, subprocess.SubprocessError):
        return None   # a binary broken mid-swap cannot answer; recovery below treats that as not installed
    m = SEMVER.search(out)
    return tuple(map(int, m.groups())) if m else None


def latest():
    # The latest release's page redirects to its tag: no API call, so no rate limit.
    req = urllib.request.Request(REPO + "/releases/latest", headers={"User-Agent": "openvibe-link-update"})
    with urllib.request.urlopen(req, timeout=30) as r:
        m = re.search(r"/tag/v(\d+)\.(\d+)\.(\d+)$", r.geturl())
    return tuple(map(int, m.groups())) if m else None


def busy():
    try:
        st = json.loads(run(["openvibe-link", "status", "--json"]).stdout or "{}")
    except (ValueError, subprocess.SubprocessError, OSError):
        return None   # no answer: the service is down, and an update is what it needs
    if st.get("jobs"):
        return "%d job(s) running" % len(st["jobs"])
    if (st.get("screen") or {}).get("state") not in (None, "off"):
        return "the screen is live"
    if st.get("desk_stream"):
        return "a desk is streaming"
    return None


def get(url, path):
    req = urllib.request.Request(url, headers={"User-Agent": "openvibe-link-update"})
    with urllib.request.urlopen(req, timeout=120) as r, open(path, "wb") as f:
        f.write(r.read())


def binary_path():
    found = os.environ.get("OPENVIBE_LINK_BINARY") or shutil.which("openvibe-link")
    if found:
        return found
    fallback = "/usr/local/bin/openvibe-link"
    return fallback if os.path.isfile(fallback) else None


def phase_file():
    return os.path.join(UPDATE_DIR, "phase.json")


def read_phase():
    try:
        return json.load(open(phase_file()))
    except (OSError, ValueError):
        return None


def write_phase(phase, tag, version, source=None):
    os.makedirs(UPDATE_DIR, exist_ok=True)
    tmp = phase_file() + ".tmp"
    with open(tmp, "w") as f:
        json.dump({"phase": phase, "tag": tag, "version": list(version), "from": list(source) if source else None}, f)
    os.replace(tmp, phase_file())


def db_files():
    if not os.path.isdir(STATE_DIR):
        return []
    return [os.path.join(STATE_DIR, n) for n in sorted(os.listdir(STATE_DIR))
            if n.endswith((".db", ".db-wal", ".db-shm", ".sqlite", ".sqlite3")) and os.path.isfile(os.path.join(STATE_DIR, n))]


def backup():
    bdir = os.path.join(UPDATE_DIR, "backup")
    os.makedirs(os.path.join(bdir, "db"), exist_ok=True)
    binary = binary_path()
    if binary and os.path.isfile(binary):
        shutil.copy2(binary, os.path.join(bdir, "openvibe-link"))
    for path in db_files():
        shutil.copy2(path, os.path.join(bdir, "db", os.path.basename(path)))
    plugins = os.path.join(STATE_DIR, "plugins")
    if os.path.isdir(plugins):
        shutil.copytree(plugins, os.path.join(bdir, "plugins"), dirs_exist_ok=True)
    if os.path.isdir(CONF_DIR):
        shutil.copytree(CONF_DIR, os.path.join(bdir, "conf"), dirs_exist_ok=True)
    os.makedirs(os.path.join(bdir, "units"), exist_ok=True)
    for name in UNITS:
        src = os.path.join(UNITS_DIR, name)
        if os.path.isfile(src):
            shutil.copy2(src, os.path.join(bdir, "units", name))


def restore():
    """Put the backed-up set back: the binary (even if the swap deleted it), the databases, the plugins, the
    config and the service units. False when anything could not be restored; the caller then keeps the
    backup and the phase so the next look retries instead of forgetting."""
    bdir = os.path.join(UPDATE_DIR, "backup")
    ok = True
    saved = os.path.join(bdir, "openvibe-link")
    target = binary_path() or "/usr/local/bin/openvibe-link"
    try:
        if os.path.isfile(saved):
            os.makedirs(os.path.dirname(target), exist_ok=True)
            shutil.copy2(saved, target)
            os.chmod(target, 0o755)
        else:
            ok = False
    except OSError:
        ok = False
    try:
        dbdir = os.path.join(bdir, "db")
        if os.path.isdir(dbdir):
            os.makedirs(STATE_DIR, exist_ok=True)
            for name in os.listdir(dbdir):
                shutil.copy2(os.path.join(dbdir, name), os.path.join(STATE_DIR, name))
    except OSError:
        ok = False
    try:
        plugins_saved = os.path.join(bdir, "plugins")
        if os.path.isdir(plugins_saved):
            dest = os.path.join(STATE_DIR, "plugins")
            shutil.rmtree(dest, ignore_errors=True)
            shutil.copytree(plugins_saved, dest)
    except OSError:
        ok = False
    try:
        conf_saved = os.path.join(bdir, "conf")
        if os.path.isdir(conf_saved):
            os.makedirs(CONF_DIR, exist_ok=True)
            for name in os.listdir(conf_saved):
                src = os.path.join(conf_saved, name)
                if os.path.isfile(src):
                    shutil.copy2(src, os.path.join(CONF_DIR, name))
    except OSError:
        ok = False
    try:
        units_saved = os.path.join(bdir, "units")
        if os.path.isdir(units_saved):
            os.makedirs(UNITS_DIR, exist_ok=True)
            for name in os.listdir(units_saved):
                shutil.copy2(os.path.join(units_saved, name), os.path.join(UNITS_DIR, name))
    except OSError:
        ok = False
    return ok


def clear_stage(tag):
    shutil.rmtree(os.path.join(UPDATE_DIR, "stage-" + str(tag)), ignore_errors=True)
    shutil.rmtree(os.path.join(UPDATE_DIR, "backup"), ignore_errors=True)


def fence():
    """Stop new work and state writes before the snapshot: latch every actuator (stop), then end the node
    and wait for it to exit (quit). False means the machine could not be quiesced, so nothing may be
    snapshotted or swapped."""
    for argv in (["openvibe-link", "stop"], ["openvibe-link", "quit"]):
        try:
            if run(argv, timeout=30).returncode != 0:
                return False
        except (subprocess.SubprocessError, OSError):
            return False
    return True


def status_version():
    try:
        st = json.loads(run(["openvibe-link", "status", "--json"], timeout=10).stdout or "{}")
    except (ValueError, subprocess.SubprocessError, OSError):
        return None
    m = SEMVER.search(str(st.get("version") or ""))
    return tuple(map(int, m.groups())) if m else None


def activated(target, wait_s=None):
    """Version agreement, not installer exit: the PATH binary reports the target AND the answering service
    reports the same version. Either alone proves nothing about what is running."""
    end = time.time() + (ACTIVATION_WAIT if wait_s is None else wait_s)
    while True:
        if installed() == target and status_version() == target:
            return True
        if time.time() >= end:
            return False
        time.sleep(min(STEP, max(0.0, end - time.time())))


def resume_quietly():
    try:
        run(["openvibe-link", "resume"], timeout=10)
    except (subprocess.SubprocessError, OSError):
        pass


def stop_service():
    """End the service before a restore puts files back. The installer may have started the service (its
    cmdInstall does) and only then failed activation, leaving it running over the new files: copying the
    snapshot underneath it races live writes and can corrupt or lose state. Best effort where there is no
    service manager; where one exists the stop completes before any byte is restored."""
    if shutil.which("systemctl"):
        try:
            run(["systemctl", "stop", "openvibe-link"], timeout=60)
        except (subprocess.SubprocessError, OSError):
            pass


def restart_service():
    """Bring the (restored) service back and release the fence latch. Best effort where there is no
    service manager; the caller verifies agreement itself when one exists."""
    if shutil.which("systemctl"):
        try:
            run(["systemctl", "restart", "openvibe-link"], timeout=60)
        except (subprocess.SubprocessError, OSError):
            pass
    resume_quietly()


def recover():
    """A previous run stopped mid-swap. Runs even when automatic updates are off: an interrupted swap is
    never left for the owner to find. Returns the exit code to use, or None when nothing needs recovery.
    Backups and the phase survive an incomplete recovery so the next look retries it."""
    ph = read_phase()
    if not ph or ph.get("phase") not in ("staged", "swap"):
        return None
    target = tuple(ph.get("version") or ())
    source = tuple(ph.get("from") or ())
    tag = ph.get("tag")
    if target and activated(target, wait_s=5):
        write_phase("done", tag, target, source)
        clear_stage(tag)
        print("recovered: %s finished installing before the stop; confirmed" % tag)
        return 0
    stop_service()
    if not restore():
        print("recovery of %s is incomplete; the backup is kept for the next look" % tag)
        return 1
    restart_service()
    if source and shutil.which("systemctl") and not activated(source):
        print("recovery of %s restored the files but the old service did not come back; the backup is kept" % tag)
        return 1
    write_phase("rolled-back", tag, target, source)
    clear_stage(tag)
    print("recovered: %s never finished installing; rolled back" % tag)
    return 1


def main():
    have = installed()
    # Recovery first, even when automatic updates are off: an interrupted swap is never left to be found.
    rec = recover()
    if rec is not None:
        return rec
    if os.path.exists(OFF):
        print("automatic updates are off")
        return 0
    want = latest()
    if not have or not want:
        print("could not tell the versions apart (have %s, latest %s)" % (have, want))
        return 0
    if want <= have:
        print("current (v%d.%d.%d)" % have)
        return 0
    why = busy()
    end = time.time() + WAIT
    while why and time.time() < end:
        time.sleep(min(STEP, max(0.0, end - time.time())))
        why = busy()
    if why:
        print("v%d.%d.%d is out; waiting: %s" % (want + (why,)))
        return 0
    tag = "v%d.%d.%d" % want
    stage = os.path.join(UPDATE_DIR, "stage-" + tag)
    os.makedirs(stage, exist_ok=True)
    script, sums = os.path.join(stage, "install.sh"), os.path.join(stage, "SHA256SUMS")
    get("%s/releases/download/%s/install.sh" % (REPO, tag), script)
    get("%s/releases/download/%s/SHA256SUMS" % (REPO, tag), sums)
    digest = hashlib.sha256(open(script, "rb").read()).hexdigest()
    listed = [line.split()[0] for line in open(sums) if line.strip().endswith(" install.sh") or line.strip().endswith("*install.sh")]
    if listed != [digest]:
        shutil.rmtree(stage, ignore_errors=True)
        print("refused %s: its install.sh does not match its SHA256SUMS" % tag)
        return 1
    args = shlex.split(open(ARGS).read()) if os.path.exists(ARGS) else []
    # Fence before the snapshot: no new jobs and no state writes while the copy is taken or the swap runs.
    # The bytes being executed are the verified ones: the stage lives in root-only storage (see UPDATE_DIR).
    if not fence():
        shutil.rmtree(stage, ignore_errors=True)
        print("refused %s: the node would not stop for the update; nothing was touched" % tag)
        return 1
    try:
        backup()
    except (OSError, shutil.Error):
        resume_quietly()
        shutil.rmtree(stage, ignore_errors=True)
        print("refused %s: the pre-update backup could not be taken; nothing was swapped" % tag)
        return 1
    write_phase("staged", tag, want, have)
    print("updating v%d.%d.%d to %s" % (have + (tag,)))
    write_phase("swap", tag, want, have)
    try:
        rc = subprocess.run(["sh", script, "--version", tag] + args, timeout=3600).returncode
    except (subprocess.SubprocessError, OSError):
        rc = 1
    if rc == 0 and activated(want):
        resume_quietly()
        write_phase("done", tag, want, have)
        clear_stage(tag)
        return 0
    # The installer failed, or it exited cleanly but the new version never actually took over: neither a
    # matching binary file nor a clean exit proves activation. Roll every piece back, verify the old
    # version is the one answering again, and only then let the backups go.
    stop_service()
    if not restore():
        print("rollback of %s is incomplete; the backup is kept for the next look" % tag)
        return 1
    restart_service()
    if have and shutil.which("systemctl") and not activated(have):
        print("rollback of %s restored the files but the old service did not come back; the backup is kept" % tag)
        return 1
    write_phase("rolled-back", tag, want, have)
    clear_stage(tag)
    print("rolled back %s: the installer %s; the previous version and data were restored" % (tag, ("exited %s" % rc) if rc else "did not activate the new version"))
    return 1


if __name__ == "__main__":
    sys.exit(main())
PY
		$SUDO sh -c "cat > /etc/systemd/system/openvibe-link-update.service" <<'EOF'
[Unit]
Description=Keep OpenVibe Link current
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=/usr/local/lib/openvibe-link/update-link
EOF
		$SUDO sh -c "cat > /etc/systemd/system/openvibe-link-update.timer" <<'EOF'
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
		$SUDO systemctl daemon-reload >/dev/null 2>&1
		if $SUDO systemctl enable --now openvibe-link-update.timer >/dev/null 2>&1; then
			say "keeps itself current: a timer installs each new release when nothing is running (--no-auto-update turns it off)"
		else
			say "warning: the update timer could not be turned on; run this installer again to update"
		fi
	fi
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

say "done. Check it with: sudo openvibe-link status   Stop everything with: sudo openvibe-link stop"
say "first run: sudo openvibe-link   (checks the link and reports this machine's first job on openvibe.link/machines)"
