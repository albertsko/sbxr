#!/usr/bin/env bash
set -euo pipefail
sections=$(readelf -SW "${1:?expected kernel ELF}")
if grep -Eq '[[:space:]]\.(debug_info|symtab)[[:space:]]' <<<"$sections"; then
	echo 'candidate contains debug info or a symbol table' >&2
	exit 1
fi
