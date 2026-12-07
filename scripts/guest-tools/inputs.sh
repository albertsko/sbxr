#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
shasum -a 256 mise.toml go.mod go.sum scripts/guest-tools/Dockerfile tasks/guest/tools \
	scripts/guest-tools/inputs.sh patches/crun/*.patch internal/guest/install/*.go
