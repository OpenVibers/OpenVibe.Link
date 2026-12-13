#!/bin/sh
# A rented machine joins OpenVibe at boot (plan S12, 2026-12-13). OpenVibe.Run passed a single-use join code as this
# machine's environment: pair with it as the compute owner's desk host, named by the rental id, forget the code, then run
# Link in the foreground until the provider stops the machine. A machine already paired (a restart) keeps its pairing.
set -eu

need() {
	eval "v=\${$1:-}"
	[ -n "$v" ] || { echo "openvibe-rental: $1 is missing: this image joins only with the code OpenVibe.Run passes" >&2; exit 64; }
}

if ! openvibe-link status --json 2>/dev/null | grep -q '"paired":true'; then
	need OV_NETWORK_URL
	need OV_PAIRING_ID
	need OV_PAIRING_CODE
	need OV_RENTAL_ID
	openvibe-link pair --network "$OV_NETWORK_URL" --pairing "$OV_PAIRING_ID" --code "$OV_PAIRING_CODE" --name "$OV_RENTAL_ID"
fi

# The code is spent: nothing Link starts needs it.
unset OV_PAIRING_CODE OV_PAIRING_ID
exec openvibe-link run
