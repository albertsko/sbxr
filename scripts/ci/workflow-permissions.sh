#!/usr/bin/env bash
set -euo pipefail

status=0
for file in "$@"; do
	violation=$(WORKFLOW_FILE=${file##*/} yq -r '
		(.permissions == "write-all" or .permissions.packages == "write") or
		([(.jobs // {} | to_entries[]) |
			select(.value.permissions == "write-all" or .value.permissions.packages == "write") |
			select(strenv(WORKFLOW_FILE) != "image.yml" or (.key != "push" and .key != "promote"))] | length > 0)
	' "$file")
	if [[ $violation == true ]]; then
		printf '%s:1: workflow-rules: packages-write\n' "$file"
		status=1
	fi
done
exit "$status"
