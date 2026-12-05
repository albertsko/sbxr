#!/usr/bin/env bash
set -euo pipefail
mise run guest-kernel:build "$ARCH" evidence builder-only
printf '### %s candidate (not admitted)\n' "$ARCH" >>"$GITHUB_STEP_SUMMARY"
cat evidence/manifest.digest evidence/SHA256SUMS >>"$GITHUB_STEP_SUMMARY"
