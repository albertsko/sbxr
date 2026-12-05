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

# The libkrun block without published checksums, plus build and floor-check tools.
pins() {
	git show "$1:mise.toml" | awk '
		/^# libkrun$/ { block=1 }
		block && !/^LIBKRUN_SHA256_/ { print }
		/^# end libkrun$/ { block=0 }
		/^go =/ || /^zig =/ || /^"github:rust-cross\/cargo-zigbuild" =/ { print }
	'
}

if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
	printf 'true\n'
	exit 0
fi

paths=$(awk '/paths: &paths/ { active=1; next } /pull_request:/ { active=0 }
	active && $1 == "-" && $2 != "mise.toml" { print $2 }' .github/workflows/libkrun.yml)
[[ -n $paths ]] || {
	printf 'true\n'
	exit 0
}
set --
while IFS= read -r path; do
	set -- "$@" "$path"
done <<<"$paths"
if ! git diff --quiet "$base" HEAD -- "$@"; then
	printf 'true\n'
	exit 0
fi

if [[ "$(pins "$base")" != "$(pins HEAD)" ]]; then
	printf 'true\n'
	exit 0
fi

printf 'false\n'
