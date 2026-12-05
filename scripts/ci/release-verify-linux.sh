#!/usr/bin/env bash
set -euo pipefail
sudo sysctl -w net.ipv4.ip_unprivileged_port_start=443
sbxr-build release-check-candidate candidate
go -C e2e test ./internal/quickstart
mise run test:quickstart prepare
archive=$(basename candidate/*_linux_amd64.tar.gz)
sha=$(jq -er --arg name "$archive" '.archives[$name]' candidate/record.json)
mise run test:quickstart "candidate/$archive" "$sha"
