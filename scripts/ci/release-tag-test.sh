#!/usr/bin/env bash
set -euo pipefail
repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
git -C "$tmp" init -q
cd "$tmp"
git config user.name Fixture
git config user.email fixture@example.invalid
git config commit.gpgSign false
git config tag.gpgSign false
git -c core.hooksPath=/dev/null commit --allow-empty -qm initial
export GITHUB_REPOSITORY=albertsko/sbxr GITHUB_REF_TYPE=tag
export GITHUB_SHA
GITHUB_SHA=$(git rev-parse HEAD)
export GITHUB_REF_NAME=v1.2.3
git tag "$GITHUB_REF_NAME"
if bash "$repo/scripts/ci/release-tag.sh"; then
	echo 'FAIL: lightweight tag accepted'
	exit 1
fi
git tag -d "$GITHUB_REF_NAME" >/dev/null
git tag -a "$GITHUB_REF_NAME" -m fixture
bash "$repo/scripts/ci/release-tag.sh"
if GITHUB_REPOSITORY=other/sbxr bash "$repo/scripts/ci/release-tag.sh"; then exit 1; fi
if GITHUB_SHA=bad bash "$repo/scripts/ci/release-tag.sh"; then exit 1; fi
git tag -a v1.2 -m fixture
if GITHUB_REF_NAME=v1.2 bash "$repo/scripts/ci/release-tag.sh"; then exit 1; fi
for tag in v1.2.3-01 v1.2.3-alpha.01 v01.2.3; do
	git tag -a "$tag" -m fixture
	if GITHUB_REF_NAME="$tag" bash "$repo/scripts/ci/release-tag.sh"; then
		echo "FAIL: invalid semver accepted: $tag"
		exit 1
	fi
done
git tag -a v1.2.3-rc.1+build.2 -m fixture
GITHUB_REF_NAME=v1.2.3-rc.1+build.2 bash "$repo/scripts/ci/release-tag.sh"
echo 'release-tag-test: PASS'
