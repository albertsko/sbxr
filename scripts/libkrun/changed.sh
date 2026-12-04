#!/usr/bin/env bash
# Prints "true" when the libkrun build inputs differ between <base> and HEAD,
# and "false" otherwise. CI uses it so unrelated mise.toml edits and new
# LIBKRUN_SHA256_* pins do not rebuild libkrun.
#
#   scripts/libkrun/changed.sh <base commit>
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
# shellcheck disable=SC1091
source scripts/_lib.sh

[[ $# -eq 1 ]] || die "usage: scripts/libkrun/changed.sh <base commit>"
base="$1"

# The libkrun block of mise.toml without the published checksums.
pins() {
	git show "$1:mise.toml" | sed -n '/^# libkrun$/,/^# end libkrun$/p' | grep -v '^LIBKRUN_SHA256_' || true
}

if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
	printf 'true\n'
	exit 0
fi

if ! git diff --quiet "$base" HEAD -- \
	go.mod go.sum internal/logging patches/libkrun scripts/_lib.sh cmd/sbxr-apt-mirror scripts/libkrun tasks/libkrun \
	.github/actions/apt-index-cache .github/workflows/libkrun.yml; then
	printf 'true\n'
	exit 0
fi

if [[ "$(pins "$base")" != "$(pins HEAD)" ]]; then
	printf 'true\n'
	exit 0
fi

printf 'false\n'
