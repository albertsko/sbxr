#!/usr/bin/env bash
set -euo pipefail

cd bin/source
../sbxr-index image-arm64/sbxr-docker.tar image-amd64/sbxr-docker.tar layout
cmp layout/index.json docker-index/index.json
cmp layout/digest docker-index/digest
printf '%s\n' "$EXPECTED_DIGEST" | cmp - layout/digest

# Copy only referenced blobs. Archive paths and permissions never control extraction.
mkdir -p layout/blobs/sha256
blob() {
	[[ $1 =~ ^sha256:[a-f0-9]{64}$ ]]
	local path="blobs/sha256/${1#sha256:}"
	tar -xOf "$archive" "$path" >"layout/$path"
	printf '%s  layout/%s\n' "${1#sha256:}" "$path" | sha256sum -c -
}

for arch in arm64 amd64; do
	archive=image-$arch/sbxr-docker.tar
	manifest=$(jq -er --arg arch "$arch" '.manifests[] | select(.platform.architecture == $arch) | .digest' layout/index.json)
	printf '%s\n' "$manifest" | cmp - "image-$arch/sbxr-docker.digest"
	blob "$manifest"
	jq -er '.config.digest, .layers[].digest' "layout/blobs/sha256/${manifest#sha256:}" |
		while read -r digest; do
			blob "$digest"
		done
done
