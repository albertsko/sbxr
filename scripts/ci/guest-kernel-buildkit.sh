#!/usr/bin/env bash
set -euo pipefail
config=/etc/docker/daemon.json
if sudo test -f "$config"; then
	sudo cat "$config"
else
	echo '{}'
fi | jq '.features["containerd-snapshotter"] = true' >"$RUNNER_TEMP/daemon.json"
sudo install -m 644 "$RUNNER_TEMP/daemon.json" "$config"
sudo systemctl restart docker
docker buildx create --name guest-kernel --driver docker-container --driver-opt "image=$BUILDKIT_IMAGE"
echo 'BUILDX_BUILDER=guest-kernel' >>"$GITHUB_ENV"
