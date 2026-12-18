#!/bin/sh
# Non-publishing smoke test for the release signing (Task CL): signs a throwaway copy of an executable with a local
# throwaway cosign key pair, verifies it and checks that a tampered copy is refused, produces and validates an SPDX
# JSON SBOM with syft, and pins the documented verification commands to the exact tag and release workflow. Runs in
# CI on every PR; it never contacts GitHub's release API or publishes anything.
set -eu

root="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

docs="$root/docs/install.md"
release="$root/.github/workflows/release.yml"
ci="$root/.github/workflows/ci.yml"

# 1. The instructions and the release workflow pin the exact selected tag and release workflow; never a tag wildcard
#    and never repository-only provenance.
grep -Fq -- '--certificate-identity "https://github.com/OpenVibers/OpenVibe.Link/.github/workflows/release.yml@refs/tags/${TAG}"' "$docs" ||
    fail "docs/install.md does not pin cosign to the exact tag and release workflow"
grep -Fq -- '--cert-identity "https://github.com/OpenVibers/OpenVibe.Link/.github/workflows/release.yml@refs/tags/${TAG}"' "$docs" ||
    fail "docs/install.md does not pin gh attestation verify to the exact tag and release workflow"
grep -Fq -- '--source-ref "refs/tags/${TAG}"' "$docs" ||
    fail "docs/install.md does not pin the provenance ref to the exact tag"
if grep -Eq 'certificate-identity-regexp|refs/tags/v\*' "$docs"; then
    fail "docs/install.md still accepts a wildcard tag"
fi
grep -Fq -- '--certificate-identity "https://github.com/OpenVibers/OpenVibe.Link/.github/workflows/release.yml@refs/tags/${GITHUB_REF_NAME}"' "$release" ||
    fail "release.yml does not verify cosign against the exact tag and release workflow"
grep -Fq -- '--cert-identity "https://github.com/OpenVibers/OpenVibe.Link/.github/workflows/release.yml@refs/tags/${GITHUB_REF_NAME}"' "$release" ||
    fail "release.yml does not verify provenance against the exact tag and release workflow"
grep -Fq -- '--source-ref "refs/tags/${GITHUB_REF_NAME}"' "$release" ||
    fail "release.yml does not pin the provenance ref to the exact tag"
test "$(grep -Fc 'GH_TOKEN: ${{ github.token }}' "$release")" -ge 2 ||
    fail "release.yml does not give the attestation verification step a GitHub token"
grep -Fq 'scripts/test-release-signing.sh' "$ci" ||
    fail "ci.yml does not run this signing smoke test"
if grep -Eq 'certificate-identity-regexp|refs/tags/v\*' "$release"; then
    fail "release.yml still accepts a wildcard tag"
fi

# 2. Sign a throwaway artifact with a temporary local key and verify it; a modified copy must fail verification.
# An explicit executable fixture (not `command -v true`, which returns the shell builtin name).
fixture_bin=/bin/true
[ -x "$fixture_bin" ] || fixture_bin=/usr/bin/true
[ -x "$fixture_bin" ] || fail "no fixture executable for the signing smoke test"
cp "$fixture_bin" "$work/artifact.bin"
chmod 755 "$work/artifact.bin"
(cd "$work" && COSIGN_PASSWORD=smoke-test-password cosign generate-key-pair >/dev/null 2>&1) ||
    fail "cosign could not create a throwaway key pair"
# --tlog-upload=false keeps the throwaway smoke-signing local (nothing is published to a transparency log).
COSIGN_PASSWORD=smoke-test-password cosign sign-blob --yes --tlog-upload=false --key "$work/cosign.key" \
    --bundle "$work/artifact.bin.sigstore.json" "$work/artifact.bin" >/dev/null ||
    fail "cosign sign-blob failed"
cosign verify-blob --offline --insecure-ignore-tlog=true --key "$work/cosign.pub" --bundle "$work/artifact.bin.sigstore.json" "$work/artifact.bin" >/dev/null 2>&1 ||
    fail "cosign verify-blob refused the freshly signed artifact"
cp "$work/artifact.bin" "$work/tampered.bin"
printf 'x' >> "$work/tampered.bin"
if cosign verify-blob --offline --insecure-ignore-tlog=true --key "$work/cosign.pub" --bundle "$work/artifact.bin.sigstore.json" "$work/tampered.bin" >/dev/null 2>&1; then
    fail "cosign verify-blob accepted a tampered artifact"
fi

# 3. syft produces a valid SPDX JSON document for the signed artifact.
syft "$work/artifact.bin" -o "spdx-json=$work/artifact.bin.spdx.json" >/dev/null 2>&1 ||
    fail "syft could not write an SPDX SBOM"
python3 - "$work/artifact.bin.spdx.json" <<'PY' || fail "the SBOM is not plausible SPDX JSON"
import json, sys
doc = json.load(open(sys.argv[1], encoding='utf-8'))
assert str(doc.get('spdxVersion', '')).startswith('SPDX-2.'), doc.get('spdxVersion')
assert doc.get('SPDXID') == 'SPDXRef-DOCUMENT', doc.get('SPDXID')
assert isinstance(doc.get('packages') or doc.get('files'), list)
PY

printf 'release signing smoke test (non-publishing): exact identity pins, sign/verify, tamper refusal and SPDX SBOM ok\n'
