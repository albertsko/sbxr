#!/usr/bin/env bash
set -euo pipefail

# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
[[ $# == 1 ]] || {
	echo 'usage: release-check-candidate.sh <candidate-dir>' >&2
	exit 2
}
cd -- "$1"

jq -e '
	type == "object" and
	(.version | type == "string" and test("^(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$")) and
	(.tag == "v" + .version) and
	(.commit | type == "string" and test("^[0-9a-f]{40}$")) and
	([.run, .attempt] | all(type == "string" and test("^[1-9][0-9]*$"))) and
	(.signer | type == "string" and length > 0) and
	(.default_image_digest | type == "string" and test("^sha256:[0-9a-f]{64}$")) and
	(.formula_sha256 | type == "string" and test("^[0-9a-f]{64}$")) and
	([.archives, .sources] | all(type == "object" and length > 0 and
		all(.[]; type == "string" and test("^[0-9a-f]{64}$"))))
' record.json >/dev/null

version=$(jq -r .version record.json)
sources=("linux-${GUEST_LINUX_VERSION}.tar.xz" kernel-amd64.config kernel-arm64.config
	"e2fsprogs-${GUEST_E2FSPROGS_VERSION}.tar.xz" "crun-${GUEST_CRUN_VERSION}.tar.gz"
	"argp-standalone-${GUEST_ARGP_STANDALONE_VERSION}.tar.gz"
	patches-crun-0001-exec-terminal-readiness.patch patches-libkrun-0001-disable-implicit-libkrunfw-lookup.patch)
archives=()
for target in darwin_arm64 linux_amd64 linux_arm64; do archives+=("sbxr_${version}_${target}.tar.gz"); done
expected_archives=$(printf '%s\n' "${archives[@]}" | jq -Rn '[inputs] | sort')
expected_sources=$(printf '%s\n' "${sources[@]}" | jq -Rn '[inputs] | sort')
jq -e --argjson archives "$expected_archives" --argjson sources "$expected_sources" \
	'(.archives | keys) == $archives and (.sources | keys) == $sources' record.json >/dev/null

temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
jq -r '.archives + .sources | to_entries[] | "\(.value)  \(.key)"' record.json | LC_ALL=C sort >"$temp/expected"
LC_ALL=C sort checksums.txt >"$temp/actual"
cmp "$temp/expected" "$temp/actual"
for file in "${sources[@]}"; do
	[[ -f $file && -s $file ]] || die "missing source: $file"
done
shasum -a 256 -c checksums.txt
printf '%s  sbxr.rb\n' "$(jq -r .formula_sha256 record.json)" | shasum -a 256 -c -

for archive in "${archives[@]}"; do
	tar -tzf "$archive" >"$temp/members"
	# Only regular files and directories are valid release payloads.
	tar -tvzf "$archive" | awk 'substr($0,1,1) != "-" && substr($0,1,1) != "d" {bad=1} END {exit bad}'
	while IFS= read -r member; do
		[[ $member != /* && /$member/ != */../* ]]
	done <"$temp/members"

	mkdir "$temp/archive"
	tar -xzf "$archive" -C "$temp/archive"
	for member in bin/sbxr libexec/sbxr/kernel libexec/sbxr/initramfs.cpio LICENSE.md LICENSES.md \
		THIRD-PARTY-NOTICES/libkrun/LICENSE; do
		[[ -f $temp/archive/$member && -s $temp/archive/$member ]] || die "missing regular member: $member"
	done
	[[ -x $temp/archive/bin/sbxr ]] || die 'host binary is not executable'

	if [[ ! -d $temp/notices ]]; then
		(cd "$repo" && scripts/ci/collect-notices.sh "$temp/notices" \
			"$temp/archive/THIRD-PARTY-NOTICES/libkrun/LICENSE")
	fi
	notices=$temp/archive/THIRD-PARTY-NOTICES
	cmp "$temp/notices/inventory.sha256" "$notices/inventory.sha256" || die 'notice inventory mismatch'
	while read -r _ member; do
		[[ -f $notices/$member && -s $notices/$member ]] || die "notice inventory mismatch: $member"
	done <"$temp/notices/inventory.sha256"
	(cd "$notices" && shasum -a 256 -c "$temp/notices/inventory.sha256") || die 'notice inventory mismatch'

	lib=libkrun.so.1
	if [[ $archive == *darwin_arm64.tar.gz ]]; then
		lib=libkrun.1.dylib
		[[ -f $temp/archive/libexec/sbxr/sbxr-keychain-helper &&
			-s $temp/archive/libexec/sbxr/sbxr-keychain-helper &&
			-x $temp/archive/libexec/sbxr/sbxr-keychain-helper ]] || die 'Darwin helper is not executable'
		printf '%s  %s\n' "$SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64" \
			"$temp/archive/libexec/sbxr/sbxr-keychain-helper" | shasum -a 256 -c -
	fi
	[[ -f $temp/archive/libexec/sbxr/$lib && -s $temp/archive/libexec/sbxr/$lib ]] ||
		die "missing regular member: libexec/sbxr/$lib"
	rm -rf -- "$temp/archive"
done
echo 'release-check-candidate: PASS'
