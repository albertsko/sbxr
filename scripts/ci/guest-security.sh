#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
repo=albertsko/sbxr
registry=ghcr.io/albertsko/sbxr-guest
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
gh api --paginate --slurp "repos/$repo/releases?per_page=100" >"$work/releases"
jq -e '[.[][] | select(.draft == false and .prerelease == false) |
	select(.tag_name | startswith("v"))] | sort_by(.published_at) | last' "$work/releases" >"$work/latest"
version=$(jq -er '.tag_name' "$work/latest")
[[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
asset=$(jq -r '[.assets[] | select(.name == "guest-checksums.txt") | .id] |
	if length == 1 then .[0] else empty end' "$work/latest")
if [[ -z $asset ]]; then
	case "$version" in
	v0.1.0 | v0.1.1 | v0.1.2 | v0.1.3)
		printf 'Skipping known pre-OCI release %s\n' "$version" >&2
		exit 0
		;;
	esac
	printf 'Missing guest checksums for %s\n' "$version" >&2
	exit 1
fi
gh api "repos/$repo/releases/assets/$asset" -H 'Accept: application/octet-stream' >"$work/checksums"
guest=$(awk -v ref="$registry:$version" '$2==ref {print $1}' "$work/checksums")
source=$(awk -v ref="$registry:$version-source" '$2==ref {print $1}' "$work/checksums")
[[ $guest =~ ^sha256:[a-f0-9]{64}$ && $source =~ ^sha256:[a-f0-9]{64}$ ]]
: >"$work/rows"
for arch in amd64 arm64; do
	go run ./cmd/sbxr-guest-artifact packages --ref "$registry@$source" \
		--guest-digest "$guest" --arch "$arch" >"$work/$arch.tsv"
	awk -F '\t' -v arch="$arch" '
		NR==1 { if ($0!="binary\tversion\tarch\tsource\tsource_version\tbuilt_using\torigin") exit 1; next }
		NF!=7 || $1=="" || $2=="" || ($3!=arch && $3!="all") || ($7!="ubuntu" && $7!="docker") {exit 1}
		END {if (NR<2) exit 1}
	' "$work/$arch.tsv"
	for origin in ubuntu docker; do
		bash scripts/ci/guest-security-index.sh "$arch" "$origin" "$work/$arch-$origin" >"$work/index"
		[[ -s $work/index ]]
		# Project away optional empty TSV fields before Bash reads them.
		awk -F '\t' -v origin="$origin" 'NR>1 && $7==origin {print $1 "\t" $2 "\t" $3}' \
			"$work/$arch.tsv" >"$work/installed"
		while IFS=$'\t' read -r package installed package_arch; do
			awk -F '\t' -v package="$package" -v arch="$package_arch" \
				'$1==package && $3==arch {print $2}' "$work/index" >"$work/versions"
			if [[ $origin == docker && ! -s $work/versions ]]; then
				printf 'Missing Docker binary %s for %s\n' "$package" "$package_arch" >&2
				exit 1
			fi
			best=$installed
			while IFS= read -r candidate; do
				status=0
				dpkg --compare-versions "$candidate" gt "$best" || status=$?
				[[ $status -le 1 ]]
				[[ $status != 0 ]] || best=$candidate
			done <"$work/versions"
			[[ $best != "$installed" ]] || continue
			printf '| %s | %s | %s | %s | %s | %s |\n' \
				"$version" "$arch" "$package" "$installed" "$best" "$origin" >>"$work/rows"
		done <"$work/installed"
	done
done
[[ -s $work/rows ]] || exit 0
printf '<!-- sbxr-guest-security:%s -->\n\n' "$guest"
# shellcheck disable=SC2016
printf 'New packages for published guest `%s` (`%s`). Cut a patch `v*` release after review.\n\n' "$version" "$guest"
printf 'Ubuntu rows are security-pocket builds. Docker rows include all newer vendor builds, not only security fixes.\n\n'
printf '| Release | Guest arch | Binary | Installed | Available | Origin |\n'
printf '| --- | --- | --- | --- | --- | --- |\n'
LC_ALL=C sort "$work/rows"
