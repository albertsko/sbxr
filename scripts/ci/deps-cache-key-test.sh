#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
repo=$PWD
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
git ls-files -z | tar --null -T - -cf - | tar -xf - -C "$temp"
cd "$temp"
export MISE_TRUSTED_CONFIG_PATHS="$temp"
for kind in libkrun kernel guest-tools; do
	case "$kind" in
	libkrun)
		target=linux-amd64
		input=cmd/sbxr/main.go
		;;
	kernel)
		target=amd64
		input=internal/host/roots/roots.go
		;;
	guest-tools)
		target=amd64
		input=internal/proto/guestapi/frame.go
		;;
	esac
	key=$(bash "$repo/scripts/ci/deps-cache-key.sh" "$kind" "$target")
	[[ $key =~ ^[0-9a-f]{64}$ ]]
	[[ $key == "$(bash "$repo/scripts/ci/deps-cache-key.sh" "$kind" "$target")" ]]
	[[ $key != "$(bash "$repo/scripts/ci/deps-cache-key.sh" "$kind" arm64)" ]]
	printf '\n' >>"$input"
	next=$(bash "$repo/scripts/ci/deps-cache-key.sh" "$kind" "$target")
	if [[ $key == "$next" ]]; then
		echo "FAIL: $kind key omitted $input" >&2
		exit 1
	fi
	printf '\n' >>mise.toml
	[[ $next != "$(bash "$repo/scripts/ci/deps-cache-key.sh" "$kind" "$target")" ]]
done
echo 'deps-cache-key-test: PASS'
