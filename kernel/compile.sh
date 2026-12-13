#!/usr/bin/env bash
set -euo pipefail

cd "$1"
make -j4 KCONFIG_ALLCONFIG=/arm64.config alldefconfig

# Kconfig silently drops options when a dependency is missing.
if grep '=y$' /arm64.config | grep -Fxv -f .config >&2; then
	printf 'Kernel configuration is missing the options above.\n' >&2
	exit 1
fi
grep -Fxq '# CONFIG_MODULES is not set' .config
make -j4 Image
