#!/usr/bin/env bash
set -euo pipefail
[[ $# == 1 ]] || {
	echo 'usage: guest-tools-sources.sh <out-dir>' >&2
	exit 2
}
mkdir -p "$1"
cd -- "$1"
temp=$(mktemp -d .download.XXXXXX)
trap 'rm -rf -- "$temp"' EXIT
fetch() {
	local file=$1 url=$2 sum=$3
	curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' "$url" -o "$temp/$file"
	printf '%s  %s\n' "$sum" "$temp/$file" | shasum -a 256 -c -
	mv "$temp/$file" "$file"
}
fetch "crun-${GUEST_CRUN_VERSION}.tar.gz" \
	"https://github.com/containers/crun/releases/download/${GUEST_CRUN_VERSION}/crun-${GUEST_CRUN_VERSION}.tar.gz" \
	"${GUEST_CRUN_SHA256}"
e2fsprogs_url="https://www.kernel.org/pub/linux/kernel/people/tytso/e2fsprogs"
fetch "e2fsprogs-${GUEST_E2FSPROGS_VERSION}.tar.xz" \
	"${e2fsprogs_url}/v${GUEST_E2FSPROGS_VERSION}/e2fsprogs-${GUEST_E2FSPROGS_VERSION}.tar.xz" \
	"${GUEST_E2FSPROGS_SHA256}"
fetch "argp-standalone-${GUEST_ARGP_STANDALONE_VERSION}.tar.gz" \
	"https://github.com/argp-standalone/argp-standalone/archive/refs/tags/${GUEST_ARGP_STANDALONE_VERSION}.tar.gz" \
	"${GUEST_ARGP_STANDALONE_SHA256}"
