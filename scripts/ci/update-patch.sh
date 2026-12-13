#!/usr/bin/env bash
set -euo pipefail

git diff -- "$@" >update.patch
if [[ ! -s update.patch ]]; then
	echo 'Already current.' >>"$GITHUB_STEP_SUMMARY"
	exit 0
fi
echo 'changed=true' >>"$GITHUB_OUTPUT"
cat >>"$GITHUB_STEP_SUMMARY" <<'EOF'
If automatic PRs are disabled, download `update.patch`, apply it with `git apply update.patch` on a branch from this commit and open a PR.
Set the repository variable `SBXR_UPDATE_PRS=true` only when Actions can push branches and create PRs.
EOF
if [[ $# == 1 ]]; then
	echo "Before merging, run \`mise run update-smoke\` on Apple silicon and Linux arm64 KVM (Lima). Attach both results. Hosted native builds do not prove arm64 boot." >>"$GITHUB_STEP_SUMMARY"
fi
