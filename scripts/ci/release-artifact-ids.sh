#!/usr/bin/env bash
set -euo pipefail
for id in "${CANDIDATE_ID:-}" "${GUEST_ID:-}" "${SOURCE_ID:-}"; do
	[[ $id =~ ^[1-9][0-9]*$ ]] || {
		echo 'Release downloads require three nonempty numeric artifact IDs.' >&2
		exit 1
	}
done
[[ $CANDIDATE_ID != "$GUEST_ID" && $CANDIDATE_ID != "$SOURCE_ID" && $GUEST_ID != "$SOURCE_ID" ]] || {
	echo 'Release artifact IDs must be distinct.' >&2
	exit 1
}
