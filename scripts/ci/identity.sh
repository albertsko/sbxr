#!/usr/bin/env bash
set -euo pipefail

case "$1" in
package) files=(bin/package/sbxr-{baseline-,}linux-amd64.tar.gz{,.sha256}) ;;
image) files=(bin/sbxr-docker.{tar,digest,packages.tsv}) ;;
*) exit 1 ;;
esac

# Job outputs travel separately from the archives and their checksum files.
digest=$(sha256sum "${files[@]}" | tee /dev/stderr | sha256sum | cut -d ' ' -f1)
if [[ -v EXPECTED ]]; then
	[[ $digest == "$EXPECTED" ]] || {
		echo "The downloaded $1 files differ from the build job." >&2
		exit 1
	}
	exit 0
fi
printf 'checksums=%s\n' "$digest" >>"$GITHUB_OUTPUT"
