#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

tasks/test
timeout 2m go -C e2e test -race ./testdata/tls-client
[[ "$(go env GOOS)" == linux ]] || exit 0
go test -race ./internal/platform/linux/secretstore
go test -race ./internal/platform/linux/backupexclude
go test -race -count=100 -run '^TestPeerReadClosedLinux$' ./internal/local/dockerapi
