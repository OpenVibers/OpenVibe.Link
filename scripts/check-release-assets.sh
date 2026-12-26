#!/bin/sh
# What a person downloads is what installs and runs (plan 54). For DIST (scripts/dist.sh's output):
# - for each platform install.sh supports, the file it downloads (its own name rule, run with a stand-in uname) is in
#   DIST, has a SHA256SUMS line that matches, and is a program for that OS and CPU (read from its header);
# - the Windows programs the site offers (and the one install.sh names) are Windows programs for their CPU;
# - each .deb, .rpm and tarball names its CPU, matches its SHA256SUMS line, carries the version openvibe.link names it
#   by for a release tag, and holds that same program (byte for byte); a tarball holds it under the name
#   `install.sh --local .` looks for, with the plugin bundle, this tree's install.sh and a SHA256SUMS both match;
# - the program built for this machine, and its copy in each package, runs and says VERSION.
#   scripts/check-release-assets.sh DIST VERSION
# OV_DESK_REQUIRED=1 also requires ov-desk; without rpmbuild here a missing .rpm is skipped, as package.sh skips it.
set -eu
DIST="${1:?usage: scripts/check-release-assets.sh DIST VERSION}"
VERSION="${2:?usage: scripts/check-release-assets.sh DIST VERSION}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DIST="$(cd "$DIST" && pwd)"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
failed=0
bad() { echo "release: $*" >&2; failed=1; }

# The kind of program a file is, from its header: ELF, Mach-O or PE, and the CPU it is for.
hex() { od -An -tx1 -j "$2" -N "$3" "$1" 2>/dev/null | tr -d ' \n'; }
kind() {
	case "$(hex "$1" 0 4)" in
	7f454c46)
		case "$(hex "$1" 4 1):$(hex "$1" 18 2)" in
		02:3e00) echo elf64-x86_64 ;; 02:b700) echo elf64-aarch64 ;; 01:2800) echo elf32-arm ;; *) echo elf-other ;;
		esac ;;
	cffaedfe)
		case "$(hex "$1" 4 4)" in 07000001) echo macho-x86_64 ;; 0c000001) echo macho-arm64 ;; *) echo macho-other ;; esac ;;
	4d5a*)
		# shellcheck disable=SC2046 # four numbers, the PE header's offset (little-endian)
		set -- "$1" $(od -An -tu1 -j 60 -N 4 "$1")
		case "$(hex "$1" $(($2 + $3 * 256 + $4 * 65536 + $5 * 16777216)) 6)" in
		504500006486) echo pe-x86_64 ;; 5045000064aa) echo pe-arm64 ;; *) echo pe-other ;;
		esac ;;
	*) echo unknown ;;
	esac
}
# A file in DIST: present, its SHA256SUMS line matches, and (with a third word) the program kind it must be.
loose() {
	[ -s "$DIST/$1" ] || { bad "$1 is missing ($2)"; return 0; }
	awk -v n="$1" '$2 == n || $2 == "*" n' "$DIST/SHA256SUMS" >"$T/line"
	if [ "$(wc -l <"$T/line")" -ne 1 ]; then bad "$1 has no single line in SHA256SUMS"
	elif ! (cd "$DIST" && sha256sum -c "$T/line" >/dev/null 2>&1); then bad "$1 does not match SHA256SUMS"; fi
	[ -z "${3:-}" ] || [ "$(kind "$DIST/$1")" = "$3" ] || bad "$1 is $(kind "$DIST/$1"), not $3 ($2)"
}
# The binary's version line, run from where a package put it.
runs() {
	out="$("$1" version </dev/null 2>&1)" || true
	case "$out" in "openvibe-link $VERSION "*) ;; *) bad "$2 says \"$out\", not openvibe-link $VERSION" ;; esac
}

[ -s "$DIST/SHA256SUMS" ] || { echo "release: $DIST/SHA256SUMS is missing" >&2; exit 1; }
# install.sh's own platform rule, so a rename on either side shows here.
# shellcheck disable=SC2016 # literal lines of install.sh
s=$(grep -n '^OS="$(uname -s)"$' "$ROOT/install/install.sh" | cut -d: -f1)
# shellcheck disable=SC2016
e=$(grep -n '^if \[ "$OS" = darwin \] && \[ "$ARCH" = armv7 \]' "$ROOT/install/install.sh" | cut -d: -f1)
if [ -z "$s" ] || [ -z "$e" ]; then echo "release: install.sh's platform block was not found" >&2; exit 1; fi
# shellcheck disable=SC2016 # the lines are for platform.sh, which expands them
{ echo 'die() { exit 3; }'; sed -n "${s},${e}p" "$ROOT/install/install.sh"; echo 'echo "$OS $ARCH"'; } >"$T/platform.sh"
mkdir "$T/stub"
# shellcheck disable=SC2016 # the stub expands its own arguments
printf '#!/bin/sh\ncase "$1" in -s) echo "$UNAME_S" ;; *) echo "$UNAME_M" ;; esac\n' >"$T/stub/uname"
chmod +x "$T/stub/uname"

host=$(sh "$T/platform.sh" 2>/dev/null) || host=""
while read -r uname_s uname_m want; do
	# shellcheck disable=SC2046 # two words: the OS and CPU install.sh picked
	set -- $(PATH="$T/stub:$PATH" UNAME_S="$uname_s" UNAME_M="$uname_m" sh "$T/platform.sh" 2>/dev/null) || true
	[ $# = 2 ] || { bad "install.sh no longer installs on $uname_s $uname_m"; continue; }
	loose "openvibe-link-$1-$2" "install.sh downloads it on $uname_s $uname_m" "$want"
	[ "$host" != "$1 $2" ] || [ ! -s "$DIST/openvibe-link-$1-$2" ] || runs "$DIST/openvibe-link-$1-$2" "openvibe-link-$1-$2"
done <<'EOF'
Linux x86_64 elf64-x86_64
Linux aarch64 elf64-aarch64
Linux armv7l elf32-arm
Darwin x86_64 macho-x86_64
Darwin arm64 macho-arm64
EOF
loose openvibe-link-windows-amd64.exe "Windows x64 download" pe-x86_64
loose openvibe-link-windows-arm64.exe "Windows ARM64 download" pe-arm64
# shellcheck disable=SC2013 # file names, one word each
for n in $(grep -o 'openvibe-link-windows-[a-z0-9]*\.exe' "$ROOT/install/install.sh" | sort -u); do
	[ -s "$DIST/$n" ] || bad "install.sh sends Windows users to $n, which is not in the release"
done
loose openvibe-link-plugins.tar.gz "install.sh downloads the plugin bundle"
loose install.sh "the updater and openvibe.link/install fetch it"
cmp -s "$ROOT/install/install.sh" "$DIST/install.sh" || bad "dist/install.sh is not this tree's install/install.sh"
for a in amd64:elf64-x86_64 arm64:elf64-aarch64; do
	if [ "${OV_DESK_REQUIRED:-0}" = 1 ] || [ -e "$DIST/ov-desk-linux-${a%%:*}" ]; then
		loose "ov-desk-linux-${a%%:*}" "install.sh downloads it on Linux ${a%%:*}" "${a#*:}"
	fi
done

# The packages: one each per CPU, each in SHA256SUMS (the site tells people to check every download against it), the
# same program inside, and it runs here when this is its CPU. For a release tag vX.Y.Z the site (OpenVibe.Network's
# server/link/page.js) links every package and tarball by the name X.Y.Z, so they must carry that version.
site=""
if printf '%s\n' "$VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then site="${VERSION#v}"; fi
pkgver="$site"
for pair in amd64:x86_64 arm64:aarch64; do
	arch="${pair%%:*}" rpmarch="${pair#*:}"
	bin="$DIST/openvibe-link-linux-$arch"
	set -- "$DIST"/openvibe-link_*_"$arch".deb
	if [ $# != 1 ] || [ ! -s "$1" ]; then bad "not one .deb for $arch"; else
		deb="$1"
		[ "$(dpkg-deb -f "$deb" Package)" = openvibe-link ] || bad "$(basename "$deb") is not the openvibe-link package"
		[ "$(dpkg-deb -f "$deb" Architecture)" = "$arch" ] || bad "$(basename "$deb") says Architecture $(dpkg-deb -f "$deb" Architecture)"
		loose "$(basename "$deb")" "the site's .deb for $arch"
		v="$(dpkg-deb -f "$deb" Version)"
		[ -z "$site" ] || [ "$v" = "$site" ] || bad "$(basename "$deb") is version $v; openvibe.link links openvibe-link_${site}_$arch.deb for $VERSION"
		[ -n "$pkgver" ] || pkgver="$v"
		if [ "$v" != "$pkgver" ] || [ "$(basename "$deb")" != "openvibe-link_${v}_$arch.deb" ]; then bad "$(basename "$deb") says Version $v"; fi
		dpkg-deb -x "$deb" "$T/deb-$arch"
		cmp -s "$bin" "$T/deb-$arch/usr/local/bin/openvibe-link" || bad "$(basename "$deb") does not carry openvibe-link-linux-$arch"
		[ "$host" != "linux $arch" ] || runs "$T/deb-$arch/usr/local/bin/openvibe-link" "$(basename "$deb")"
	fi
	set -- "$DIST"/openvibe-link-*-1."$rpmarch".rpm
	if [ ! -e "$1" ] && ! command -v rpmbuild >/dev/null 2>&1; then
		echo "release: no rpmbuild here, the .rpm for $rpmarch is skipped" >&2
	elif [ $# != 1 ] || [ ! -s "$1" ]; then bad "not one .rpm for $rpmarch"
	elif [ -n "$pkgver" ] && [ "$(basename "$1")" != "openvibe-link-$pkgver-1.$rpmarch.rpm" ]; then bad "$(basename "$1") is not version $pkgver"
	else
		loose "$(basename "$1")" "the site's .rpm for $rpmarch"
		mkdir "$T/rpm-$rpmarch"
		rpm2cpio "$1" | (cd "$T/rpm-$rpmarch" && cpio -idm --quiet)
		cmp -s "$bin" "$T/rpm-$rpmarch/usr/local/bin/openvibe-link" || bad "$(basename "$1") does not carry openvibe-link-linux-$arch"
		[ "$host" != "linux $arch" ] || runs "$T/rpm-$rpmarch/usr/local/bin/openvibe-link" "$(basename "$1")"
	fi
done
for t in linux:amd64 linux:arm64 darwin:amd64 darwin:arm64; do
	os="${t%%:*}" arch="${t#*:}"
	name="openvibe-link_${pkgver}_${os}_$arch.tar.gz"
	[ -s "$DIST/$name" ] || { bad "$name is missing"; continue; }
	loose "$name" "the site's tarball for $os $arch"
	mkdir "$T/tar-$os-$arch"
	tar -xzf "$DIST/$name" -C "$T/tar-$os-$arch"
	set -- "$T/tar-$os-$arch"/*/
	if [ $# != 1 ] || [ ! -d "$1" ]; then bad "$name does not unpack to one folder"; continue; fi
	d="${1%/}"
	# `sudo ./install.sh --local .` copies exactly these two and the folder's SHA256SUMS, and refuses them unless each
	# has its own line there that matches (install/install.sh: "---- download ----", plan 313).
	cmp -s "$DIST/openvibe-link-$os-$arch" "$d/openvibe-link-$os-$arch" || bad "$name does not carry openvibe-link-$os-$arch for install.sh --local"
	cmp -s "$DIST/openvibe-link-plugins.tar.gz" "$d/openvibe-link-plugins.tar.gz" || bad "$name does not carry the plugin bundle"
	if [ ! -s "$d/SHA256SUMS" ]; then bad "$name has no SHA256SUMS, so install.sh --local refuses it"; else
		for f in "openvibe-link-$os-$arch" openvibe-link-plugins.tar.gz; do
			awk -v n="$f" '$2 == n || $2 == "*" n' "$d/SHA256SUMS" >"$T/line"
			if [ "$(wc -l <"$T/line")" -ne 1 ]; then bad "$name's SHA256SUMS has no single line for $f"
			elif ! (cd "$d" && sha256sum -c "$T/line" >/dev/null 2>&1); then bad "$name's SHA256SUMS does not match its $f"; fi
		done
	fi
	cmp -s "$ROOT/install/install.sh" "$d/install.sh" || bad "$name does not carry this install.sh"
	[ "$host" != "$os $arch" ] || [ ! -e "$d/openvibe-link-$os-$arch" ] || runs "$d/openvibe-link-$os-$arch" "$name"
done

[ "$failed" = 0 ] || exit 1
echo "release: every download install.sh and the site offer is present, checksummed, for its platform, and packaged as the same program"
