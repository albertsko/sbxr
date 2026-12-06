#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

tasks/test
[[ "$(go env GOOS)" == linux ]] || exit 0
go test -race ./internal/platform/linux/secretstore
go test -race ./internal/platform/linux/backupexclude
