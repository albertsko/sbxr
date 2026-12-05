#!/usr/bin/env bash
set -euo pipefail

log=$(mktemp)
cleanup_enabled=0
exec 3>&1 4>&2
finish() {
	local result=$?
	[[ $cleanup_enabled == 0 ]] || cleanup
	exec 1>&3 2>&4
	if [[ $result != 0 ]]; then
		cat "$log" >&2
	else
		printf 'release installation passed for %s\n' "$GITHUB_REF_NAME"
	fi
	rm -f -- "$log"
	exit "$result"
}
trap finish EXIT
exec >"$log" 2>&1

[[ "${GITHUB_ACTIONS:-}" == true && "${RUNNER_ENVIRONMENT:-}" == github-hosted && "$(uname -sm)" == "Darwin arm64" ]]
export HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_INSTALL_CLEANUP=1 HOMEBREW_NO_ANALYTICS=1
export HOMEBREW_CACHE="$RUNNER_TEMP/brew-cache"
RECORD_SHA=$(shasum -a 256 candidate/record.json | cut -d ' ' -f 1)
tap=albertsko/tap
formula="$tap/sbxr"
cellar=$(brew --cellar)
tap_repo=$(brew --repo "$tap")
[[ ! -e "$cellar/sbxr" && ! -e "$tap_repo" ]]
cd "$RUNNER_TEMP"
version="${GITHUB_REF_NAME#v}"
archive="sbxr_${version}_darwin_arm64.tar.gz"
gh release download "$GITHUB_REF_NAME" -R "$GITHUB_REPOSITORY" -p record.json -p "$archive"
printf '%s  record.json\n' "$RECORD_SHA" | shasum -a 256 --check --quiet -
sha="$(jq -er --arg archive "$archive" '.archives[$archive]' record.json)"
printf '%s  %s\n' "$sha" "$archive" | shasum -a 256 --check --quiet -

brew tap "$tap"
cleanup() {
	brew uninstall --force "$formula" || :
	brew untap "$tap" || :
}
cleanup_enabled=1
digest=$(jq -er .formula_sha256 record.json)
formula_path="$(brew --repo "$tap")/Formula/sbxr.rb"
printf '%s  %s\n' "$digest" "$formula_path" | shasum -a 256 --check --quiet -
brew install "$formula"
prefix="$(brew --prefix "$formula")"
for path in bin/sbxr libexec/sbxr/{sbxr-keychain-helper,libkrun.1.dylib}; do
	tar -xOzf "$archive" "$path" | cmp - "$prefix/$path"
done
cdhash() {
	codesign -dvvv "$1" 2>&1 | sed -n 's/^CDHash=//p'
}
tar -xOzf "$archive" libexec/sbxr/libkrun.1.dylib >archive-libkrun
expected="$(cdhash archive-libkrun)"
[[ "$expected" =~ ^[0-9a-f]{40}$ && "$(cdhash "$prefix/libexec/sbxr/libkrun.1.dylib")" == "$expected" ]]
[[ "$("$prefix/bin/sbxr" --version)" == "sbxr version $version" ]]
# The installed helper must pass its integrity check in this Homebrew layout, not only match bytes.
ls -ld "$cellar"
doctor="$(HOME="$RUNNER_TEMP" "$prefix/bin/sbxr" doctor --json)"
printf '%s\n' "$doctor"
jq -e '.checks[] | select(.name == "keychain_helper") | .status == "pass"' <<<"$doctor" >/dev/null
brew uninstall "$formula"
brew untap "$tap"
cleanup_enabled=0
