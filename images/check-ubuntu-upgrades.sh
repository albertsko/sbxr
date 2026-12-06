#!/usr/bin/env bash
set -euo pipefail

UBUNTU_SOURCES=${UBUNTU_SOURCES:-/etc/apt/sources.list.d/ubuntu.sources}
simulation=$(LC_ALL=C apt-get "$@" -o Dir::Etc::sourcelist="$UBUNTU_SOURCES" \
	-o Dir::Etc::sourceparts=- -s upgrade --with-new-pkgs)
result=0
kept_back=0
while IFS= read -r line; do
	case "$line" in
	"Inst "*)
		printf '%s\n' "$line" >&2
		result=1
		;;
	"The following packages have been kept back:")
		printf '%s\n' "$line" >&2
		kept_back=1
		result=1
		;;
	"  "*)
		if [[ "$kept_back" = 1 ]]; then
			printf '%s\n' "$line" >&2
		fi
		;;
	*) kept_back=0 ;;
	esac
done <<<"$simulation"
exit "$result"
