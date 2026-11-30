#!/usr/bin/env bash
set -euo pipefail

arch="${1:?guest architecture required}"
targets=("linux_$arch")
case "$arch/$(uname -m)" in
amd64/x86_64) ;;
arm64/aarch64) targets+=(darwin_arm64) ;;
*) exit 1 ;;
esac

work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
mkdir evidence
version="$(jq -er .version candidate/record.json)"
jq -e --arg commit "$GITHUB_SHA" --arg run "$GITHUB_RUN_ID" \
	'.commit == $commit and .run == $run' candidate/record.json >/dev/null
key_dir="$(tasks/image/build --arch "$arch" --print-dir)"
key="$(basename "$(dirname "$key_dir")")"
members=(kernel initramfs.cpio root.ext4 manifest.json kernel-NOTICE.txt)
for n in 1 2; do
	tasks/image/build --arch "$arch" --no-cache --out "$work/build" 2>&1 | tee "evidence/build-$n.log"
	build="$work/build/linux-$arch"
	(cd "$build" && sha256sum --check --quiet SHA256SUMS)
	cp "$build/SHA256SUMS" "evidence/build-$n.sha256"
	for target in "${targets[@]}"; do
		name="sbxr_${version}_${target}.tar.gz"
		sha="$(jq -er --arg name "$name" '.archives[$name]' candidate/record.json)"
		printf '%s  %s\n' "$sha" "candidate/$name" | sha256sum --check
		tar -xzf "candidate/$name" -C "$work" "${members[@]/#/libexec/sbxr/}"
		for member in "${members[@]}"; do
			cmp "$build/$member" "$work/libexec/sbxr/$member"
			printf 'build=%s member=%s sha256=%s\n' "$n" "$member" "$(sha256sum "$build/$member" | cut -d ' ' -f 1)"
		done >>"evidence/$sha.txt"
		printf 'archive=%s sha256=%s commit=%s run=%s input_key=%s\n' \
			"$name" "$sha" "$GITHUB_SHA" "$GITHUB_RUN_ID" "$key" >>"evidence/$sha.txt"
		rm -rf -- "$work/libexec"
	done
	rm -rf -- "$work/build"
done
cmp evidence/build-{1,2}.sha256
