#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

runner_temp=${RUNNER_TEMP:-${TMPDIR:-/tmp}}
tasks/keychain-helper "$runner_temp/sbxr-keychain-helper"
first=$(mktemp -d "$runner_temp/sbxr-helper-first.XXXXXX")
second=
temp=
trap 'rm -rf -- "$first" "${second:-}" "${temp:-}"' EXIT
second=$(mktemp -d "$runner_temp/sbxr-helper-second.XXXXXX")
mkdir -p "$first/cache" "$first/tmp" "$second/cache" "$second/tmp"
mkdir -p artifacts/keychain-helper
GOCACHE="$first/cache" GOTMPDIR="$first/tmp" packaging/build-keychain-helper "$first/sbxr-keychain-helper"
GOCACHE="$second/cache" GOTMPDIR="$second/tmp" packaging/build-keychain-helper "$second/sbxr-keychain-helper"
cmp "$first/sbxr-keychain-helper" "$second/sbxr-keychain-helper"
strings "$first/sbxr-keychain-helper" >"$first/strings"
if grep -F '/Users/' "$first/strings"; then
	echo "helper contains a local /Users/ path" >&2
	exit 1
fi
digest_line=$(shasum -a 256 "$first/sbxr-keychain-helper")
digest=${digest_line%% *}
echo "Built helper SHA-256: $digest"
test "$digest" = "$SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64"
cp "$first/sbxr-keychain-helper" artifacts/keychain-helper/sbxr-keychain-helper
shasum -a 256 artifacts/keychain-helper/sbxr-keychain-helper >artifacts/keychain-helper/sbxr-keychain-helper.sha256

temp=$(mktemp -d "$HOME/.sbxr-kc-XXXXXXXX")
TMPDIR="$temp" go test -race -count=1 -v ./internal/platform/darwin/secretstore
