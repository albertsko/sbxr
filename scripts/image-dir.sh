#!/usr/bin/env bash
set -euo pipefail
arch=${1:?architecture required}
cache="${XDG_CACHE_HOME:-$HOME/.cache}/sbxr/deps"
variant=dev
if [[ -v SBXR_GUEST_ROOT || -v SBXR_GUEST_UNITS ]]; then
	variant="test-$({
		printf '%s\n' "${SBXR_GUEST_UNITS:-}"
		if [[ -n "${SBXR_GUEST_ROOT:-}" ]]; then
			(cd "$SBXR_GUEST_ROOT" && find . -type f -print0 | sort -z | xargs -0 sha256sum)
		fi
	} | sha256sum | cut -c1-16)"
fi
printf '%s/image/%s/linux-%s\n' "$cache" "$variant" "$arch"
