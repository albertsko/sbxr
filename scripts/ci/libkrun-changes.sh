#!/usr/bin/env bash
set -euo pipefail
if [[ "$EVENT" == workflow_dispatch || "$GITHUB_REF" == refs/tags/* ]]; then
	build=true
else
	build="$(scripts/libkrun/changed.sh "$BASE")"
fi
printf 'build=%s\n' "$build" >>"$GITHUB_OUTPUT"
