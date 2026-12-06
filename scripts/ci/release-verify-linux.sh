#!/usr/bin/env bash
set -euo pipefail
[[ -c /dev/kvm && -r /dev/kvm && -w /dev/kvm ]] || {
	echo 'Release boot verification requires accessible /dev/kvm.' >&2
	exit 1
}
sudo sysctl -w net.ipv4.ip_unprivileged_port_start=443
sbxr-build release-check-candidate candidate
jq -e --arg run "$GITHUB_RUN_ID" --arg commit "$GITHUB_SHA" --arg tag "$GITHUB_REF_NAME" \
	'.run == $run and .commit == $commit and .tag == $tag' candidate/record.json >/dev/null
sbxr-guest-artifact verify-release --record candidate/record.json \
	--guest-layout guest-layout --source-layout source-layout
QUICKSTART_GUEST_LAYOUT="$(realpath guest-layout)"
QUICKSTART_GUEST_DIGEST="$(jq -er .guest_digest candidate/record.json)"
QUICKSTART_GUEST_TOOL="$(command -v sbxr-guest-artifact)"
export QUICKSTART_GUEST_LAYOUT QUICKSTART_GUEST_DIGEST QUICKSTART_GUEST_TOOL
go -C e2e test ./internal/quickstart
mise run test:quickstart prepare
archive=$(basename candidate/*_linux_amd64.tar.gz)
sha=$(jq -er --arg name "$archive" '.archives[$name]' candidate/record.json)
mise run test:quickstart "candidate/$archive" "$sha"
