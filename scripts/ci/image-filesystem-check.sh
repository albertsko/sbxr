#!/usr/bin/env bash
set -euo pipefail
image=${1:?image required}
root=${2:?mount point required}
features=$(tune2fs -l "$image")
if grep -q '^Filesystem features:.*has_journal' <<<"$features"; then
	echo 'FAIL root image has a journal' >&2
	exit 1
fi
if touch "$root/must-not-write"; then
	echo 'FAIL root image is writable' >&2
	exit 1
fi
