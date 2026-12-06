#!/usr/bin/env bash
# Runs commands in Ubuntu on the Docker host's native architecture.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
mise_version="$(sed -n 's/^min_version = "\(.*\)"/\1/p' mise.toml)"
exec docker run --rm --pull always -i -v "$(pwd):/work" -w /work \
	-e "MISE_VERSION=$mise_version" -e MISE_TRUSTED_CONFIG_PATHS=/work "${LIBKRUN_BUILD_IMAGE:?Run through mise}" bash -s -- "$@" <<'BASH'
set -euo pipefail
restore_output_owner() {
	[[ ! -d dist ]] || chown --reference=/work dist
	[[ ! -d dist/libkrun ]] || chown -R --reference=/work dist/libkrun
}
# The bind mount's owner also accounts for rootless Docker's UID mapping.
trap restore_output_owner EXIT
apt-get update
apt-get install -y --no-install-recommends ca-certificates curl git gcc libc6-dev binutils pkg-config
curl --fail --silent --show-error --location https://mise.run | sh
export PATH="/root/.local/bin:$PATH"
mise install go rust
mise exec -- "$@"
BASH
