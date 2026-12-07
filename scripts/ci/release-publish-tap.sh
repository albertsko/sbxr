#!/usr/bin/env bash
set -euo pipefail
# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
[[ $# == 2 ]] || die 'usage: release-publish-tap.sh <candidate-dir> <stage-dir>'
candidate=$(cd -- "$1" && pwd)
umask 077
# The caller retains the prepared checkout until the release is public and the tap push finishes.
mkdir -- "$2"
temp=$(cd -- "$2" && pwd)
if [[ -z ${TAP_DEPLOY_KEY_FILE:-} ]]; then
	printf '%s\n' "${TAP_DEPLOY_KEY:?TAP_DEPLOY_KEY is required}" >"$temp/key"
	export TAP_DEPLOY_KEY_FILE=$temp/key
fi
unset TAP_DEPLOY_KEY
"$scripts/release-check-candidate.sh" "$candidate"
version=$(jq -r .version "$candidate/record.json")
archive_sha=$(jq -r --arg name "sbxr_${version}_darwin_arm64.tar.gz" '.archives[$name]' "$candidate/record.json")
"$scripts/release-formula.sh" "$version" "$archive_sha" >"$temp/expected.rb"
cmp "$temp/expected.rb" "$candidate/sbxr.rb" || die 'candidate formula drift'
gh api meta --jq '.ssh_keys[] | "github.com " + .' >"$temp/known_hosts"
printf -v GIT_SSH_COMMAND 'ssh -i %q -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=%q' \
	"$TAP_DEPLOY_KEY_FILE" "$temp/known_hosts"
export GIT_SSH_COMMAND
git clone --depth 1 git@github.com:albertsko/homebrew-tap.git "$temp/checkout"
cd "$temp/checkout"
git config core.sshCommand "$GIT_SSH_COMMAND"
formula=Formula/sbxr.rb
if [[ -f $formula ]]; then
	current=$(sed -n 's/^  version "\([^"]*\)"$/\1/p' "$formula")
	[[ $current =~ ^(0|[1-9][0-9]{0,8})(\.(0|[1-9][0-9]{0,8})){2}$ ]] || die 'tap version is invalid'
	IFS=. read -r old_major old_minor old_patch <<<"$current"
	IFS=. read -r new_major new_minor new_patch <<<"$version"
	for pair in "$old_major:$new_major" "$old_minor:$new_minor" "$old_patch:$new_patch"; do
		old=${pair%:*}
		new=${pair#*:}
		((10#$old < 10#$new)) && break
		((10#$old <= 10#$new)) || die 'tap downgrade rejected'
	done
	if [[ $current == "$version" ]]; then
		cmp "$formula" "$candidate/sbxr.rb" || die 'tap formula drift'
		echo 'release-publish-tap: already current'
		exit
	fi
fi
mkdir -p Formula
cp "$candidate/sbxr.rb" "$formula"
git add -- "$formula"
git -c user.name=sbxr-release -c user.email=release@sbxr.dev commit -m "chore: update sbxr to $version" -- "$formula"
echo 'release-publish-tap: prepared'
