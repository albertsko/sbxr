#!/usr/bin/env bash
set -euo pipefail
umask 022
export LC_ALL=C

if [[ $# != 3 ]]; then
	echo 'Usage: source.sh VERIFIED_INPUT_DIR BUILD_RESULTS_DIR NEW_OUTPUT_DIR' >&2
	exit 2
fi
inputs=$(realpath -- "$1")
builds=$(realpath -- "$2")
mkdir -- "$3"
output=$(realpath -- "$3")
repo=$(git rev-parse --show-toplevel)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
prefix=sbxr-kernel-v${KERNEL_VERSION:?}-${KERNEL_REVISION:?}
dir=$scratch/$prefix-source
mkdir -p -- "$dir"/{upstream,seeds,configs,sbxr}

# Preserve the signed complete upstream tarball, not just the selected build files.
cp -- "$inputs"/linux.tar.{xz,sign} "$dir/upstream/"
cp -- "$inputs"/*.seed "$dir/seeds/"
for arch in amd64 arm64; do
	cp -- "$builds/$arch/review/kernel.config" "$dir/configs/$arch.config"
	# Verify that the resolved config belongs to the exact binary that will be released.
	tar -xOzf "$builds/$arch/$prefix-linux-$arch.tar.gz" kernel.config | cmp - "$dir/configs/$arch.config"
done

# The tagged producer tree includes the recipe, locks, notices, workflow and installation scripts.
git -C "$repo" archive HEAD | tar -xf - -C "$dir/sbxr"
cp -- "$inputs/src/COPYING" "$dir/COPYING"
cp -R -- "$inputs/src/LICENSES" "$dir/LICENSES"
cp -- "$repo/scripts/guest-kernel/README.md" "$dir/README.md"
git -C "$repo" rev-parse HEAD >"$dir/sbxr-commit"
(
	cd "$dir"
	printf '%s  %s\n' "${KERNEL_SOURCE_SHA256:?}" upstream/linux.tar.xz \
		"${KERNEL_SEED_SHA256_AMD64:?}" seeds/amd64.seed \
		"${KERNEL_SEED_SHA256_ARM64:?}" seeds/arm64.seed | sha256sum --check --strict -
)
tar --sort=name --format=gnu --owner=0 --group=0 --numeric-owner \
	--mode='u+rwX,go+rX,go-w' --mtime="@${KERNEL_EPOCH:?}" \
	-C "$scratch" -cf - "$prefix-source" | gzip -n >"$scratch/source.tar.gz"
mv -- "$scratch/source.tar.gz" "$output/$prefix-source.tar.gz"
