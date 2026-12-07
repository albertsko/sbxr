#!/usr/bin/env bash
set -euo pipefail

[[ $# == 2 ]] || {
	echo 'usage: collect-notices.sh <out-dir> <libkrun-license-file>' >&2
	exit 2
}
mkdir -p "$1"
out=$(cd "$1" && pwd)
test -s "$2"
mkdir -p "$out/libkrun"
cp "$2" "$out/libkrun/LICENSE"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
# Download the full module graph without adding transitive checksums to the checkout.
cp go.mod go.sum "$work/"
go mod download -modfile="$work/go.mod" all
go list -modfile="$work/go.mod" -m -json all |
	jq -r 'select(.Main != true) | [.Path, (.Replace.Dir // .Dir)] | @tsv' >"$work/modules"
while IFS=$'\t' read -r module directory; do
	test -d "$directory"
	find "$directory" -type f -name 'NOTICE*' -print0 >"$work/notices"
	while IFS= read -r -d '' notice; do
		relative=${notice#"$directory/"}
		test -s "$notice"
		mkdir -p "$out/$module/$(dirname "$relative")"
		cp "$notice" "$out/$module/$relative"
	done <"$work/notices"
done <"$work/modules"

cd "$out"
find . -type f ! -name inventory.sha256 -print0 | xargs -0 shasum -a 256 |
	LC_ALL=C sort >"$work/inventory.sha256"
mv "$work/inventory.sha256" inventory.sha256
