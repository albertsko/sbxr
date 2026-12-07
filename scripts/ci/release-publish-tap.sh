#!/usr/bin/env bash
set -euo pipefail
# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
[[ $# == 1 ]] || die 'usage: release-publish-tap.sh <candidate-dir>'
candidate=$(cd -- "$1" && pwd)
"$scripts/release-check-candidate.sh" "$candidate"
version=$(jq -r .version "$candidate/record.json")
archive_sha=$(jq -r --arg name "sbxr_${version}_darwin_arm64.tar.gz" '.archives[$name]' "$candidate/record.json")
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
"$scripts/release-formula.sh" "$version" "$archive_sha" >"$temp/expected.rb"
cmp "$temp/expected.rb" "$candidate/sbxr.rb" || die 'candidate formula drift'
umask 077
printf '%s\n' "${TAP_DEPLOY_KEY:?TAP_DEPLOY_KEY is required}" >"$temp/key"
unset TAP_DEPLOY_KEY
gh api meta --jq '.ssh_keys[] | "github.com " + .' >"$temp/known_hosts"
export GIT_SSH_COMMAND="ssh -i $temp/key -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes"
GIT_SSH_COMMAND+=" -o UserKnownHostsFile=$temp/known_hosts"
git clone --depth 1 git@github.com:albertsko/homebrew-tap.git "$temp/tap"
cd "$temp/tap"
formula=Formula/sbxr.rb
if [[ -f $formula ]]; then
	current=$(sed -n 's/^  version "\([^"]*\)"$/\1/p' "$formula")
	[[ $current =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || die 'tap version is invalid'
	# Compare numeric components without relying on GNU sort on macOS.
	IFS=. read -r old_major old_minor old_patch <<<"$current"
	IFS=. read -r new_major new_minor new_patch <<<"$version"
	for pair in "$old_major:$new_major" "$old_minor:$new_minor" "$old_patch:$new_patch"; do
		old=${pair%:*}
		new=${pair#*:}
		[[ ${#old} -le ${#new} ]] || die 'tap downgrade rejected'
		[[ ${#old} -ge ${#new} ]] || break
		[[ $old == "$new" || $old < $new ]] || die 'tap downgrade rejected'
		[[ $old == "$new" ]] || break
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
# A concurrent change rejects this push rather than replacing another publisher's work.
git push origin HEAD
echo 'release-publish-tap: PASS'
