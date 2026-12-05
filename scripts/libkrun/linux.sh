#!/usr/bin/env bash
# Runs commands in Ubuntu on the Docker host's native architecture.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
mise_version="$(sed -n 's/^min_version = "\(.*\)"/\1/p' mise.toml)"
exec docker run --rm -i -v "$(pwd):/work" -w /work \
	-e "MISE_VERSION=$mise_version" -e MISE_TRUSTED_CONFIG_PATHS=/work ubuntu:26.04 bash -s -- "$@" <<'BASH'
set -euo pipefail
apt-get update
apt-get install -y --no-install-recommends ca-certificates curl git gcc libc6-dev binutils pkg-config
curl --fail --silent --show-error --location https://mise.run | sh
export PATH="/root/.local/bin:$PATH"
mise install go rust
exec mise exec -- "$@"
BASH
