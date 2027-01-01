#!/bin/sh
# Plan 313: an offline install or upgrade (install.sh --local DIR) checks every file against the release's SHA256SUMS
# before anything here changes, as a download does. Runs install.sh's own download, binary and ov-desk steps (extracted,
# as test-install-update.sh does the updater) into a temp folder: no root, no service, nothing on this machine changes.
# - a good folder installs the Link and ov-desk;
# - a folder with no SHA256SUMS, a truncated binary, or a SHA256SUMS without the plugin bundle's line is refused, and the
#   Link already installed stays as it was;
# - an ov-desk that does not match is not installed, and the install says so;
# - a download whose SHA256SUMS has no line for the plugin bundle is refused too (it used to pass).
#   scripts/test-install-local.sh [DIST]   with DIST (after scripts/dist.sh): each Linux and macOS tarball as well.
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
installer="$here/../install/install.sh"
DIST="${1:-}"
[ -z "$DIST" ] || DIST="$(cd "$DIST" && pwd)"
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT

{
	printf '%s\n' 'set -eu' 'SUDO=""' \
		"say() { printf '%s\\n' \"openvibe-link: \$*\"; }" \
		"tell() { printf '%s\\n' \"openvibe-link: \$*\"; }" \
		"die() { printf '%s\\n' \"openvibe-link: error: \$*\" >&2; exit 1; }"
	# install.sh makes its temp folder before the download steps (the release updater runs from it first): take
	# those two lines too.
	awk '/^TMP="\$\(mktemp -d\)"$/{print; getline; print; exit}' "$installer"
	awk '/^# ---- download ----$/{f=1} /^# ---- service account/{exit} f' "$installer"
} > "$T/steps.sh"
grep -q '^TMP=' "$T/steps.sh" || fail "install.sh's temp folder was not found"
grep -q '^BIN_NAME=' "$T/steps.sh" || fail "install.sh's download steps were not found"

sums() { ( cd "$1" && sha256sum -- * > SHA256SUMS ); }
# release DIR: what one release ships for linux/amd64, with its SHA256SUMS.
release() {
	mkdir -p "$1"
	printf '#!/bin/sh\necho "openvibe-link v9.9.9 linux/amd64"\n' > "$1/openvibe-link-linux-amd64"
	printf '#!/bin/sh\necho ov-desk\n' > "$1/ov-desk-linux-amd64"
	printf 'plugins' > "$1/openvibe-link-plugins.tar.gz"
	chmod 0755 "$1/openvibe-link-linux-amd64" "$1/ov-desk-linux-amd64"
	sums "$1"
}
# try_install [--local DIR | --base URL] [OS ARCH]: runs the steps into a fresh $T/bin that already holds an old Link.
try_install() {
	rm -rf "${T:?}/bin"
	mkdir -p "$T/bin"
	printf '#!/bin/sh\necho "openvibe-link v1.0.0 old"\n' > "$T/bin/openvibe-link"
	chmod 0755 "$T/bin/openvibe-link"
	local_dir="" base=""
	if [ "$1" = --local ]; then local_dir="$2"; else base="$2"; fi
	set +e
	OS="${3:-linux}" ARCH="${4:-amd64}" LOCAL="$local_dir" TAG=latest REPO_URL=http://127.0.0.1:9 BIN_DIR="$T/bin" \
		OPENVIBE_LINK_BASE="$base" sh "$T/steps.sh" > "$T/out" 2>&1
	code=$?
	set -e
	out="$(cat "$T/out")"
}
old() { "$T/bin/openvibe-link" | grep -q 'v1.0.0 old' || fail "$1: the Link already installed was replaced"; }

# A good folder: the Link and ov-desk are installed.
release "$T/good"
try_install --local "$T/good"
[ "$code" = 0 ] || fail "a good folder was refused: $out"
"$T/bin/openvibe-link" | grep -q v9.9.9 || fail "a good folder did not install the Link: $out"
cmp -s "$T/good/ov-desk-linux-amd64" "$T/bin/ov-desk" || fail "a good folder did not install ov-desk: $out"

# No SHA256SUMS: refused, nothing changes.
cp -R "$T/good" "$T/nosums" && rm "$T/nosums/SHA256SUMS"
try_install --local "$T/nosums"
{ [ "$code" != 0 ] && printf '%s' "$out" | grep -q 'SHA256SUMS not found'; } || fail "a folder without SHA256SUMS was installed: $out"
old "no SHA256SUMS"
[ ! -e "$T/bin/ov-desk" ] || fail "no SHA256SUMS: ov-desk was installed"

# A binary cut short in the copy: refused, nothing changes.
cp -R "$T/good" "$T/cut" && printf '#!/bin/sh\n' > "$T/cut/openvibe-link-linux-amd64"
try_install --local "$T/cut"
{ [ "$code" != 0 ] && printf '%s' "$out" | grep -q 'refusing to install'; } || fail "a cut binary was installed: $out"
old "a cut binary"

# The binary from another release beside this one's SHA256SUMS: refused.
release "$T/other" && printf '#!/bin/sh\necho "openvibe-link v9.9.8"\n' > "$T/other/openvibe-link-linux-amd64"
cp "$T/good/SHA256SUMS" "$T/other/SHA256SUMS"
try_install --local "$T/other"
[ "$code" != 0 ] || fail "another release's binary was installed: $out"
old "another release's binary"

# A SHA256SUMS without the plugin bundle's line: unchecked is not good.
cp -R "$T/good" "$T/noline" && grep -v plugins "$T/good/SHA256SUMS" > "$T/noline/SHA256SUMS"
try_install --local "$T/noline"
[ "$code" != 0 ] || fail "a plugin bundle with no line in SHA256SUMS was installed: $out"
old "no line for the plugin bundle"

# An ov-desk that does not match: the Link is installed, ov-desk is not, and it says so.
cp -R "$T/good" "$T/desk" && printf 'other' > "$T/desk/ov-desk-linux-amd64"
try_install --local "$T/desk"
[ "$code" = 0 ] || fail "a bad ov-desk stopped the install: $out"
[ ! -e "$T/bin/ov-desk" ] || fail "an ov-desk that does not match was installed"
printf '%s' "$out" | grep -q 'ov-desk-linux-amd64 is missing from SHA256SUMS or does not match' || fail "a bad ov-desk was skipped silently: $out"

# The download path makes the same check (a stub release site).
mkdir -p "$T/site"
cp "$T/noline/"* "$T/site/"
python3 -I -u -m http.server 0 --bind 127.0.0.1 --directory "$T/site" > "$T/http.log" 2>&1 &
srv=$!
trap 'kill "$srv" 2>/dev/null; rm -rf "$T"' EXIT
port=""
i=0
while [ -z "$port" ] && [ "$i" -lt 50 ]; do
	port="$(sed -n 's/.*port \([0-9][0-9]*\).*/\1/p' "$T/http.log" | head -n 1)"
	[ -n "$port" ] || sleep 0.1
	i=$((i + 1))
done
[ -n "$port" ] || fail "the stub release site did not start"
try_install --base "http://127.0.0.1:$port"
[ "$code" != 0 ] || fail "a download with no line for the plugin bundle was installed: $out"
old "a download with no line for the plugin bundle"
cp "$T/good/SHA256SUMS" "$T/site/SHA256SUMS"
try_install --base "http://127.0.0.1:$port"
[ "$code" = 0 ] || fail "a good download was refused: $out"
"$T/bin/openvibe-link" | grep -q v9.9.9 || fail "a good download did not install the Link: $out"

# The real tarballs: each installs offline as unpacked.
if [ -n "$DIST" ]; then
	n=0
	for tgz in "$DIST"/openvibe-link_*_linux_*.tar.gz "$DIST"/openvibe-link_*_darwin_*.tar.gz; do
		[ -e "$tgz" ] || continue
		name="$(basename "$tgz" .tar.gz)"
		os_arch="${name#openvibe-link_*_}"
		mkdir -p "$T/tgz/$name"
		tar -xzf "$tgz" -C "$T/tgz/$name"
		dir="$(find "$T/tgz/$name" -mindepth 1 -maxdepth 1 -type d)"
		try_install --local "$dir" "${os_arch%_*}" "${os_arch#*_}"
		[ "$code" = 0 ] || fail "$(basename "$tgz") does not install offline: $out"
		cmp -s "$dir/openvibe-link-${os_arch%_*}-${os_arch#*_}" "$T/bin/openvibe-link" || fail "$(basename "$tgz"): the Link was not installed"
		n=$((n + 1))
	done
	[ "$n" = 4 ] || fail "expected 4 tarballs in $DIST, found $n"
fi
echo "test-install-local: ok"
