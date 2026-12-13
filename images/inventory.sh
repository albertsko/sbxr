#!/usr/bin/env bash
set -euo pipefail

# Read the package inventory from the final layer without booting the image.
cd -- "$1"
digest="$(tar -xOf image.tar index.json |
	jq -er '.manifests | select(length == 1) | .[0].digest')"
layer="$(tar -xOf image.tar "blobs/sha256/${digest#sha256:}" |
	jq -er '.layers[-1].digest')"
tar -xOf image.tar "blobs/sha256/${layer#sha256:}" |
	tar -xzOf - usr/share/sbxr-packages.tsv >packages.tsv
test -s packages.tsv
printf '%s\n' "$digest" >digest
