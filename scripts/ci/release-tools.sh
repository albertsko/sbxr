#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$RUNNER_TEMP/release-tools"
go build -o "$RUNNER_TEMP/release-tools/sbxr-build" ./cmd/sbxr-build
go build -o "$RUNNER_TEMP/release-tools/sbxr-guest-artifact" ./cmd/sbxr-guest-artifact
printf '%s\n' "$RUNNER_TEMP/release-tools" >>"$GITHUB_PATH"
