#!/usr/bin/env bash
# Run in the vendored libkrun source tree, before archiving it.
set -euo pipefail

export LC_ALL=C
shopt -s nocaseglob nullglob
local_prefix="($(pwd -P)/"

check_license() {
	local dir=$1 license=$2 file
	# A single license file does not cover both terms of these declarations.
	case "$license" in
	'Apache-2.0 AND BSD-3-Clause')
		test -s "$dir/LICENSE-APACHE"
		test -s "$dir/LICENSE-BSD-3-Clause"
		return
		;;
	'(MIT OR Apache-2.0) AND Unicode-3.0')
		test -s "$dir/LICENSE-UNICODE"
		[[ -s $dir/LICENSE-MIT || -s $dir/LICENSE-APACHE ]]
		return
		;;
	'' | *' AND '*)
		echo "Review license declaration for $dir: $license" >&2
		exit 1
		;;
	esac
	for file in "$dir"/{license*,copying*,unlicense*}; do
		[[ -f $file && -s $file ]] && return
	done
	echo "Missing license text for $dir" >&2
	exit 1
}

for target in aarch64-apple-darwin x86_64-unknown-linux-gnu aarch64-unknown-linux-gnu; do
	report=$target.tsv
	printf 'crate\tversion\tlicense\tpath\n' >"$report"
	cargo tree --frozen --target "$target" -p libkrun --no-default-features --features blk,net \
		--edges normal,build --prefix none --format '{p}|{l}' |
		sed 's/ (\*)$//' | sort -u |
		while IFS='|' read -r package license; do
			read -r name version source <<<"$package"
			dir=vendor/$name-${version#v}
			if [[ $source == "$local_prefix"*")" ]]; then
				dir=${source#"$local_prefix"}
				dir=${dir%)}
			fi
			test -s "$dir/Cargo.toml"
			printf '%s\t%s\t%s\t%s\n' "$name" "${version#v}" "$license" "$dir" >>"$report"
			[[ $dir == vendor/* ]] || continue
			check_license "$dir" "$license"
		done
	grep -q '^libkrun[[:space:]]' "$report"
	grep -q 'vendor/' "$report"
done

# Include nested notices and extra vendored licenses, not just one file per crate.
find LICENSE AUTHORS src vendor -type f \( -name Cargo.toml -o -iname 'licen[cs]e*' -o -iname 'unlicense*' \
	-o -iname 'copying*' -o -iname 'copyright*' -o -iname 'notice*' -o -iname 'authors*' \
	-o -iname 'contributors*' -o -iname 'patents*' \) -print0 |
	tar -czf "$1" --null -T - ./*.tsv sbxr-rust-version build-offline.sh sbxr-check.c
