#!/bin/sh
# scripts/check-release-assets.sh on a real dist (it must pass), then on copies with one fault each (each must fail and
# say what is wrong): the ways an advertised download stops installing while every file name still looks right.
#   scripts/test-release-assets.sh DIST VERSION        (CI: after scripts/dist.sh ci)
set -eu
DIST="$(cd "${1:?usage: scripts/test-release-assets.sh DIST VERSION}" && pwd)"
VERSION="${2:?usage: scripts/test-release-assets.sh DIST VERSION}"
cd "$(dirname "$0")/.."
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
check="$(pwd)/scripts/check-release-assets.sh"

sh "$check" "$DIST" "$VERSION" || { echo "FAIL: the real dist does not pass"; exit 1; }

n=0
# A fresh copy of the real dist in $D (the last one removed: a release dist is hundreds of megabytes).
copy() { [ -z "${D:-}" ] || rm -rf "$D"; n=$((n + 1)); D="$T/d$n"; cp -R "$DIST" "$D"; }
resum() { (cd "$D" && rm -f SHA256SUMS && sha256sum -- * >"$T/sums" && mv "$T/sums" SHA256SUMS); }
# The check must fail on $D and say $2.
fails() {
	if sh "$check" "$D" "${3:-$VERSION}" >"$T/out" 2>&1; then echo "FAIL: $1 passed"; cat "$T/out"; exit 1; fi
	grep -qF -- "$2" "$T/out" || { echo "FAIL: $1 did not say \"$2\""; cat "$T/out"; exit 1; }
	echo "ok: $1"
}

copy
rm "$D/openvibe-link-linux-armv7" && resum
fails "no Raspberry Pi 32-bit program" "openvibe-link-linux-armv7 is missing (install.sh downloads it on Linux armv7l)"

copy
cp "$D/openvibe-link-linux-arm64" "$D/openvibe-link-linux-amd64" && resum
fails "an ARM64 program under the x64 name" "openvibe-link-linux-amd64 is elf64-aarch64, not elf64-x86_64"

copy
cp "$D/openvibe-link-windows-amd64.exe" "$D/openvibe-link-windows-arm64.exe" && resum
fails "an x64 program under the Windows ARM64 name" "openvibe-link-windows-arm64.exe is pe-x86_64, not pe-arm64"

copy
grep -v ' openvibe-link-darwin-arm64$' "$D/SHA256SUMS" >"$T/sums" && mv "$T/sums" "$D/SHA256SUMS"
fails "a program without its checksum" "openvibe-link-darwin-arm64 has no single line in SHA256SUMS"

copy
printf x >>"$D/openvibe-link-darwin-amd64"
fails "a program changed after its checksum" "openvibe-link-darwin-amd64 does not match SHA256SUMS"

copy
deb=$(cd "$D" && echo openvibe-link_*_amd64.deb)
dpkg-deb -R "$D/$deb" "$T/deb"
cp "$D/openvibe-link-linux-arm64" "$T/deb/usr/local/bin/openvibe-link"
(cd "$T/deb" && find usr -type f -exec md5sum {} + | sort -k2 >DEBIAN/md5sums)
dpkg-deb --build --root-owner-group "$T/deb" "$D/$deb" >/dev/null && rm -rf "$T/deb" && resum
fails "a .deb carrying another program" "$deb does not carry openvibe-link-linux-amd64"

copy
tgz=$(cd "$D" && echo openvibe-link_*_linux_amd64.tar.gz)
mkdir "$T/tgz" && tar -xzf "$D/$tgz" -C "$T/tgz"
top=$(cd "$T/tgz" && echo *)
mv "$T/tgz/$top/openvibe-link-linux-amd64" "$T/tgz/$top/openvibe-link"
tar -czf "$D/$tgz" -C "$T/tgz" "$top" && rm -rf "$T/tgz" && resum
fails "a tarball whose program install.sh --local cannot find" "$tgz does not carry openvibe-link-linux-amd64 for install.sh --local"

# install.sh --local refuses an unpacked tarball without its own SHA256SUMS (plan 313).
copy
tgz=$(cd "$D" && echo openvibe-link_*_linux_arm64.tar.gz)
mkdir "$T/tgz" && tar -xzf "$D/$tgz" -C "$T/tgz"
top=$(cd "$T/tgz" && echo *)
rm "$T/tgz/$top/SHA256SUMS"
tar -czf "$D/$tgz" -C "$T/tgz" "$top" && rm -rf "$T/tgz" && resum
fails "a tarball without the SHA256SUMS install.sh --local needs" "$tgz has no SHA256SUMS, so install.sh --local refuses it"

copy
tgz=$(cd "$D" && echo openvibe-link_*_darwin_amd64.tar.gz)
mkdir "$T/tgz" && tar -xzf "$D/$tgz" -C "$T/tgz"
top=$(cd "$T/tgz" && echo *)
grep -v ' openvibe-link-plugins.tar.gz$' "$T/tgz/$top/SHA256SUMS" >"$T/sums" && mv "$T/sums" "$T/tgz/$top/SHA256SUMS"
tar -czf "$D/$tgz" -C "$T/tgz" "$top" && rm -rf "$T/tgz" && resum
fails "a tarball whose SHA256SUMS lacks the plugin bundle" "$tgz's SHA256SUMS has no single line for openvibe-link-plugins.tar.gz"

copy
deb=$(cd "$D" && echo openvibe-link_*_amd64.deb)
grep -v " $deb\$" "$D/SHA256SUMS" >"$T/sums" && mv "$T/sums" "$D/SHA256SUMS"
fails "a .deb without its checksum" "$deb has no single line in SHA256SUMS"

copy
tgz=$(cd "$D" && echo openvibe-link_*_darwin_arm64.tar.gz)
awk -v n="$tgz" '$2 == n { $1 = sprintf("%064d", 0) } { print $1 "  " $2 }' "$D/SHA256SUMS" >"$T/sums" && mv "$T/sums" "$D/SHA256SUMS"
fails "a tarball whose checksum is wrong" "$tgz does not match SHA256SUMS"

# A release tag the packages were not built for: openvibe.link links openvibe-link_0.0.0_amd64.deb for v0.0.0.
copy
fails "packages named for another version than the tag" "openvibe.link links openvibe-link_0.0.0_amd64.deb for v0.0.0" v0.0.0

copy
fails "a program that says another version" "not openvibe-link v999.0.0-not-built" v999.0.0-not-built

echo "release asset checks: all $n faults caught"
