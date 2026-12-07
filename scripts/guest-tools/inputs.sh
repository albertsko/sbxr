#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C

case ${1:-} in
amd64 | arm64) arch=$1 ;;
*)
	echo "usage: inputs.sh amd64|arm64" >&2
	exit 2
	;;
esac

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
repo=$PWD
go_dirs=$(CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go list -deps -test \
	-f '{{if .Module}}{{if .Module.Main}}{{.Dir}}{{end}}{{end}}' ./internal/guest/install |
	sed '/^$/d' | sort -u)
paths=(mise.toml go.mod go.sum scripts/guest-tools/Dockerfile tasks/guest/tools
	scripts/guest-tools/inputs.sh patches/crun/*.patch)
while IFS= read -r dir; do
	for file in "${dir#"$repo/"}"/*.go; do paths+=("$file"); done
done <<<"$go_dirs"
shasum -a 256 "${paths[@]}"
