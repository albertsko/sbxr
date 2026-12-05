#!/usr/bin/env bash
set -euo pipefail
cd assets
prefix="sbxr-kernel-${GITHUB_REF_NAME#guest-kernel-}"
sha256sum "$prefix-linux-amd64.tar.gz" "$prefix-linux-arm64.tar.gz" "$prefix-source.tar.gz" \
	"$prefix-builder-linux-amd64.oci.tar" "$prefix-builder-linux-arm64.oci.tar" | cmp - SHA256SUMS
members=$(find . -mindepth 1 -print0 | tr -cd '\000' | wc -c)
[[ $members -eq 6 ]]
