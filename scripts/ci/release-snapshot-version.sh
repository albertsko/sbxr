#!/usr/bin/env bash
set -euo pipefail
latest=$(gh release view --repo albertsko/sbxr --json tagName --jq .tagName)
[[ $latest =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || {
	echo "Expected a stable public release tag, got: $latest" >&2
	exit 1
}
printf '%s.%s.%s\n' "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "$((BASH_REMATCH[3] + 1))"
