#!/usr/bin/env bash
set -euo pipefail
candidate=$1

tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
umask 077
printf '%s\n' "$TAP_DEPLOY_KEY" >"$tmp/key"
unset TAP_DEPLOY_KEY
# GitHub's published Ed25519 host key (https://api.github.com/meta).
echo 'github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl' >"$tmp/known_hosts"
export GIT_SSH_COMMAND="ssh -F /dev/null -o BatchMode=yes -o IdentitiesOnly=yes -i '$tmp/key'"
GIT_SSH_COMMAND+=" -o StrictHostKeyChecking=yes -o UserKnownHostsFile='$tmp/known_hosts'"
git clone --single-branch --branch main git@github.com:albertsko/homebrew-tap.git "$tmp/tap"
tap="$tmp/tap"
file=Formula/sbxr.rb
version="$(jq -er .version "$candidate/record.json")"
digest="$(jq -er .formula_sha256 "$candidate/record.json")"
if [[ -e "$tap/$file" ]] && ! cmp -s "$candidate/sbxr.rb" "$tap/$file"; then
	old="$(sed -n 's/^  version "\([0-9][0-9A-Za-z.+-]*\)"$/\1/p' "$tap/$file")"
	[[ -n "$old" && "$old" != "$version" ]]                    # Never repair drift or downgrade.
	dpkg --compare-versions "${old/-/\~}" lt "${version/-/\~}" # Tilde sorts prereleases before stable.
	curl --fail --silent --show-error --location \
		"https://github.com/albertsko/sbxr/releases/download/v$old/sbxr.rb" -o "$tmp/sbxr.rb"
	cmp "$tmp/sbxr.rb" "$tap/$file"
fi
if ! cmp -s "$candidate/sbxr.rb" "$tap/$file"; then
	mkdir -p "$tap/Formula"
	cp "$candidate/sbxr.rb" "$tap/$file"
	git -C "$tap" add -- "$file"
	git -C "$tap" -c user.name='github-actions[bot]' \
		-c user.email='41898282+github-actions[bot]@users.noreply.github.com' commit -m "sbxr $version"
	git -C "$tap" push origin HEAD:main
fi
commit="$(git -C "$tap" rev-parse HEAD)"
curl --fail --silent --show-error --retry 4 --retry-all-errors \
	"https://raw.githubusercontent.com/albertsko/homebrew-tap/$commit/$file" -o "$tmp/published.rb"
printf '%s  %s\n' "$digest" "$tmp/published.rb" | sha256sum --check --quiet -
