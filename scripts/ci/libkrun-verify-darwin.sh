#!/usr/bin/env bash
set -euo pipefail
tar -xzf dist/libkrun/darwin-arm64/*.tar.gz -C "$RUNNER_TEMP" libkrun.1.dylib
mise exec -- scripts/libkrun/check.sh darwin-arm64 "$RUNNER_TEMP/libkrun.1.dylib"
