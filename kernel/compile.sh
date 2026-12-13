#!/usr/bin/env bash
set -euo pipefail

cd "$1"
config=$2
target=$3
jobs=$4
make -j"$jobs" KCONFIG_ALLCONFIG="$config" alldefconfig

# Kconfig silently drops options when a dependency is missing.
if grep '=y$' "$config" | grep -Fxv -f .config >&2; then
	printf 'Kernel configuration is missing the options above.\n' >&2
	exit 1
fi
grep -Fxq '# CONFIG_MODULES is not set' .config
make -j"$jobs" "$target"
