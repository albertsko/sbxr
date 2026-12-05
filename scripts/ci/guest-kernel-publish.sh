#!/usr/bin/env bash
set -euo pipefail
gh release create "$GITHUB_REF_NAME" assets/* \
	--verify-tag --latest=false --title "$GITHUB_REF_NAME" \
	--notes 'Linux guest kernels, corresponding source and native OCI builders.'
gh release download "$GITHUB_REF_NAME" --dir downloaded
diff -qr assets downloaded
commit=$(git rev-parse HEAD)
for archive in downloaded/*; do
	gh attestation verify "$archive" --repo "$GITHUB_REPOSITORY" \
		--signer-workflow "$GITHUB_REPOSITORY/.github/workflows/guest-kernel.yml" \
		--source-ref "$GITHUB_REF" --source-digest "$commit"
done
