#!/bin/sh
# install.sh --restream: a person who only restreams reads about seven lines, ffmpeg comes from the system's package
# manager (or is left out with --no-ffmpeg, or the install goes on without it when that fails), and what pip and the
# package manager print goes to a log that is named only when something failed. Runs install.sh's own functions and
# its steps from pairing to the end, extracted, against a stand-in Link and stand-in package managers: no root, no
# service, nothing on this machine changes.
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
installer="$here/../install/install.sh"
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT

fn() { awk -v f="$1" '$0 ~ "^"f"\\(\\) \\{" {p=1} p {print} p && /^}$/ {exit}' "$installer"; }
{
	printf '%s\n' 'set -eu'
	for f in say tell logged die ffmpeg_hint ffmpeg_get pair_with install_exit; do fn "$f"; done
} > "$T/functions.sh"
for f in ffmpeg_get install_exit logged; do grep -q "^$f() {" "$T/functions.sh" || fail "install.sh has no $f"; done
awk '/^# --restream on its own/{f=1} f{print} f && /^fi$/{exit}' "$installer" > "$T/quiet.sh"
grep -q 'QUIET=1' "$T/quiet.sh" || fail "install.sh's quiet choice was not found"
awk '/^CLAIM=0$/{f=1} f{print} f && /then CLAIM=1; fi$/{exit}' "$installer" > "$T/claim.sh"
grep -q 'CLAIM=1' "$T/claim.sh" || fail "install.sh's claim choice was not found"
{
	cat "$T/functions.sh"
	printf '%s\n' 'trap '"'"'install_exit $?'"'"' EXIT'
	# shellcheck disable=SC2016 # install.sh's own words, not expanded here
	grep -F 'tell "installed $BIN_DIR/openvibe-link' "$installer"
	awk '/^# ---- pair ----$/{f=1} f' "$installer"
} > "$T/steps.sh"
grep -q 'tell "installed' "$T/steps.sh" || fail "install.sh's installed line was not found"

# Which flags make the quiet install: --restream on its own, with a pairing; never with a role or the robot's claim.
# shellcheck disable=SC2034,SC1091,SC2030 # quiet.sh reads them, in its own subshell
quiet() {
	( RESTREAM=0 WORKER=0 CLAIM=0 COMPUTER="" DESK_HOST=0 AI=0 DRIVER=none QUIET=0
	  eval "$1"
	  . "$T/quiet.sh"
	  printf '%s' "$QUIET" )
}
[ "$(quiet 'RESTREAM=1')" = 1 ] || fail "--restream on its own is not quiet"
[ "$(quiet ':')" = 0 ] || fail "an install without --restream is quiet"
for other in WORKER=1 CLAIM=1 COMPUTER=ask DESK_HOST=1 DESK_HOST=shared AI=1 DRIVER=adeept; do
	[ "$(quiet "RESTREAM=1 $other")" = 0 ] || fail "--restream with $other is quiet: its steps must say themselves"
done

# --restream with no code never starts the robot's claim (a code to approve on openvibe.bot), and stays quiet; the one
# command with no flags still claims.
# shellcheck disable=SC2034,SC1091,SC2030,SC2031 # claim.sh and quiet.sh read them, each in its own subshell
claim() {
	( CLAIM_OK=1 CODE="" ROBOT_ID="" NETWORK="" PAIRING="" RESTREAM=0 WORKER=0 COMPUTER="" DESK_HOST=0 AI=0 DRIVER=none QUIET=0
	  eval "$1"
	  . "$T/claim.sh"
	  . "$T/quiet.sh"
	  printf '%s %s' "$CLAIM" "$QUIET" )
}
[ "$(claim ':')" = "1 0" ] || fail "the one command with no flags no longer claims: $(claim ':')"
[ "$(claim 'RESTREAM=1')" = "0 1" ] || fail "--restream with no code starts the robot's claim or is not quiet: $(claim 'RESTREAM=1')"
[ "$(claim 'RESTREAM=1 CODE=ABCD-1234 NETWORK=https://openvibe.network')" = "0 1" ] || fail "--restream with a code"

# say in the quiet install: only warnings.
got="$(QUIET=1 sh -c ". '$T/functions.sh'; say 'platform linux/amd64'; say 'warning: something'; tell 'installed'")"
[ "$got" = "$(printf 'openvibe-link: warning: something\nopenvibe-link: installed')" ] || fail "quiet say: $got"

# The stand-ins: a Link that pairs and switches restream on, package managers that log what they were asked and make
# an ffmpeg (or fail, with FAKE_PM_FAIL=1), and only the tools the steps use (no ffmpeg of this machine).
mkdir -p "$T/bin" "$T/base"
for tool in sh cat grep uname rm env id sed chmod; do ln -s "$(command -v "$tool")" "$T/base/$tool"; done
cat > "$T/bin/openvibe-link" <<EOF
#!/bin/sh
case "\$1" in
version) echo "openvibe-link v9.9.9 linux/amd64" ;;
status) echo '{"paired":false}' ;;
pair) echo "Paired on https://openvibe.network as lnk_0123. Credential saved to /etc/openvibe-link/credentials.json (mode 600)."
      echo "Start it: \\\`openvibe-link run\\\` or \\\`sudo openvibe-link install\\\`."
      [ -z "\${FAKE_PAIR_FAIL:-}" ] || { echo "the code was refused" >&2; exit 1; } ;;
restream) echo "\$*" >> "$T/restream.log"; echo "Sending from this machine is on. Link's service sends your streams." ;;
esac
EOF
chmod 0755 "$T/bin/openvibe-link"
pm() {
	rm -rf "$T/pm" && mkdir -p "$T/pm"
	for p in "$@"; do
		cat > "$T/pm/$p" <<EOF
#!/bin/sh
echo "$p \$*" >> "$T/pm.log"
echo "Reading package lists... Done (what $p says while it works)"
case "\$*" in update*) exit 0 ;; esac
[ -z "\${FAKE_PM_FAIL:-}" ] || { echo "E: Unable to locate package ffmpeg"; exit 100; }
case "\$*" in *install*|*-S*|*add*) printf '#!/bin/sh\n' > "$T/pm/ffmpeg"; chmod 0755 "$T/pm/ffmpeg" ;; esac
EOF
		chmod 0755 "$T/pm/$p"
	done
}
# run [VAR=value…]: the steps from pairing to the end, quiet, with a code, into $out / $err / $code.
run() {
	: > "$T/pm.log"
	: > "$T/restream.log"
	log="$(mktemp "$T/install.XXXXXX")"
	set +e
	env PATH="$T/pm:$T/base" TMP="$T/tmp" SUDO="" BIN_DIR="$T/bin" CONF="$T/conf" STATE="$T/state" REPO_URL=https://github.com/OpenVibers/OpenVibe.Link \
		CODE=ABCD-1234 NETWORK=https://openvibe.network PAIRING=pair_1 NAME=Studio ROBOT_ID="" CLAIM=0 SERVICE=0 LOCAL="" \
		RESTREAM=1 NO_FFMPEG=0 QUIET=1 KEEP_LOG=0 INSTALL_LOG="$log" "$@" sh "$T/steps.sh" > "$T/out" 2> "$T/err"
	code=$?
	set -e
	out="$(cat "$T/out")"
	err="$(cat "$T/err")"
}

# The quiet install with apt: seven lines, in order, and nothing of pair's, apt's or the first run's own words.
pm apt-get
run
[ "$code" = 0 ] || fail "the quiet install failed: $out $err"
lines="$(printf '%s\n' "$out" | wc -l | tr -d ' ')"
[ "$lines" -le 10 ] || fail "the quiet install printed $lines lines: $out"
want="openvibe-link: installed $T/bin/openvibe-link (openvibe-link v9.9.9 linux/amd64)
openvibe-link: paired with OpenVibe as Studio
openvibe-link: ffmpeg: installed with apt
openvibe-link: restream is on: Link's service sends your streams to the places you chose \"My machine\" for on OpenVibe
openvibe-link: how many places this machine carries: the upload test in Link's panel, or: sudo openvibe-link restream test
openvibe-link: stop restreaming: sudo openvibe-link restream off
openvibe-link: remove Link: sudo openvibe-link uninstall, then the rest as https://github.com/OpenVibers/OpenVibe.Link/blob/main/docs/install.md#uninstall says"
[ "$out" = "$want" ] || fail "the quiet install said:
$out
want:
$want"
[ -z "$err" ] || fail "the quiet install wrote to stderr: $err"
grep -qx 'apt-get install -y -q ffmpeg' "$T/pm.log" || fail "apt was not asked for ffmpeg: $(cat "$T/pm.log")"
grep -qx 'restream on' "$T/restream.log" || fail "restream was not turned on"
[ ! -e "$log" ] || fail "the log of an install that went well was kept"

# apt cannot install it (even after an update): one line, the install goes on without it, and the log is named.
pm apt-get
run FAKE_PM_FAIL=1
[ "$code" = 0 ] || fail "a failed ffmpeg install stopped the install: $out $err"
printf '%s' "$out" | grep -q '^openvibe-link: ffmpeg: apt could not install it, so Link goes on without it' || fail "a failed ffmpeg install was not said: $out"
printf '%s' "$out" | grep -q '^openvibe-link: restream is on. It waits for ffmpeg: ' || fail "what restream waits for was not said: $out"
[ "$(cat "$T/pm.log")" = "$(printf 'apt-get install -y -q ffmpeg\napt-get update -q\napt-get install -y -q ffmpeg')" ] || fail "apt: $(cat "$T/pm.log")"
printf '%s' "$err" | grep -qF "what pip and the package manager said is in $log" || fail "the log was not named: $err"
grep -q 'Unable to locate package ffmpeg' "$log" || fail "apt's own words are not in the log"

# --no-ffmpeg: no package manager is asked.
pm apt-get
run NO_FFMPEG=1
{ [ "$code" = 0 ] && [ ! -s "$T/pm.log" ]; } || fail "--no-ffmpeg asked a package manager: $(cat "$T/pm.log")"
printf '%s' "$out" | grep -q '^openvibe-link: ffmpeg: left out (--no-ffmpeg)' || fail "--no-ffmpeg was not said: $out"

# Each package manager, with what it is asked.
for c in "dnf:dnf install -y -q ffmpeg-free" "pacman:pacman -S --noconfirm --needed ffmpeg" \
	"zypper:zypper --non-interactive install ffmpeg" "apk:apk add -q ffmpeg" "brew:brew install ffmpeg"; do
	p="${c%%:*}"
	pm "$p"
	run
	{ [ "$code" = 0 ] && [ "$(cat "$T/pm.log")" = "${c#*:}" ]; } || fail "$p was asked: $(cat "$T/pm.log") ($out $err)"
	printf '%s' "$out" | grep -q "^openvibe-link: ffmpeg: installed with $p\$" || fail "$p: $out"
done

# No package manager Link knows, and an ffmpeg that is there already.
pm
run
printf '%s' "$out" | grep -q '^openvibe-link: ffmpeg: no package manager here that Link knows' || fail "no package manager: $out"
pm apt-get
printf '#!/bin/sh\n' > "$T/pm/ffmpeg" && chmod 0755 "$T/pm/ffmpeg"
run
[ ! -s "$T/pm.log" ] || fail "apt was asked for an ffmpeg that is there"
printf '%s' "$out" | grep -q "^openvibe-link: ffmpeg: uses the one at $T/pm/ffmpeg\$" || fail "the ffmpeg there: $out"

# A pairing that fails in the quiet install shows what pair said, and stops.
pm apt-get
run FAKE_PAIR_FAIL=1
[ "$code" != 0 ] || fail "a refused pairing went on"
printf '%s' "$err" | grep -q 'the code was refused' || fail "what pair said was hidden: $err"
printf '%s' "$err" | grep -q 'openvibe-link: error: not paired' || fail "the refused pairing was not said: $err"

# --restream with no code on a machine that is not paired: no code is asked for, it says how to add this machine, and
# that restreaming waits for it; restream is still turned on and the install ends well.
pm apt-get
run CODE="" NETWORK="" PAIRING=""
[ "$code" = 0 ] || fail "the quiet install with no code failed: $out $err"
lines="$(printf '%s\n' "$out" | wc -l | tr -d ' ')"
[ "$lines" -le 10 ] || fail "the quiet install with no code printed $lines lines: $out"
printf '%s' "$out" | grep -qx 'openvibe-link: not paired yet: add this machine on openvibe.bot/machines and run the command shown there with --restream added' ||
	fail "how to pair this machine was not said: $out"
printf '%s' "$out" | grep -qx 'openvibe-link: restream is on. It waits for this machine to be paired (the line above). Link tries again every minute.' ||
	fail "what restream waits for was not said: $out"
! printf '%s' "$out" | grep -q 'paired with\|sends your streams\|openvibe.bot/link\|a robot' || fail "the unpaired install says it pairs or sends: $out"
grep -qx 'restream on' "$T/restream.log" || fail "restream was not turned on with no code"

# With --worker (not quiet) every step says itself as before, and the first run line stays.
pm apt-get
run QUIET=0
[ "$code" = 0 ] || fail "the install with --worker failed: $out $err"
printf '%s' "$out" | grep -q '^Paired on https://openvibe.network' || fail "pair's own lines were hidden with --worker: $out"
printf '%s' "$out" | grep -q '^openvibe-link: first run: sudo openvibe-link' || fail "the first run line is gone with --worker: $out"

# pip's and setuptools' warnings go to the log, which is named only when a step failed.
# shellcheck disable=SC2016 # the stand-in's own script
printf '#!/bin/sh\necho "DEPRECATION: setuptools.installer is deprecated"\nexit "${FAKE_PIP_EXIT:-0}"\n' > "$T/pip" && chmod 0755 "$T/pip"
for exit_code in 0 1; do
	log="$(mktemp "$T/install.XXXXXX")"
	set +e
	got="$(TMP="$T/tmp" INSTALL_LOG="$log" KEEP_LOG=0 QUIET=0 FAKE_PIP_EXIT=$exit_code sh -c ". '$T/functions.sh'; trap 'install_exit \$?' EXIT; logged '$T/pip' install x" 2>&1)"
	status=$?
	set -e
	[ "$status" = "$exit_code" ] || fail "pip exited $exit_code, the installer $status"
	case "$exit_code:$got" in
	0:) [ ! -e "$log" ] || fail "the log of a pip that went well was kept" ;;
	1:"openvibe-link: what pip and the package manager said is in $log") grep -q DEPRECATION "$log" || fail "pip's words are not in the log" ;;
	*) fail "pip exited $exit_code and the installer said: $got" ;;
	esac
done
printf 'ok: --restream is quiet on its own, installs ffmpeg or goes on without it, and keeps pip in a log\n'
