#!/usr/bin/env bash
set -euo pipefail

# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
[[ $# == 2 ]] || {
	echo 'usage: release-formula.sh <version> <darwin-arm64-sha256>' >&2
	exit 2
}
[[ $1 =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
[[ $2 =~ ^[0-9a-f]{64}$ ]] || die 'invalid archive SHA-256'
[[ ${SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64:-} =~ ^[0-9a-f]{64}$ ]]
repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
url="https://github.com/albertsko/sbxr/releases/download/v$1/sbxr_$1_darwin_arm64.tar.gz"
sed -e "s|{{ .Version }}|$1|g" -e "s|{{ .ArchiveURL }}|$url|g" \
	-e "s|{{ .DarwinArm64SHA256 }}|$2|g" \
	-e "s|{{ .HelperSHA256 }}|$SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64|g" \
	"$repo/packaging/homebrew/sbxr.rb.tmpl"
