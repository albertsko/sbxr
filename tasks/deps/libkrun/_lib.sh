#!/usr/bin/env bash

stage_dir=""
libkrun_lock_helper=""

libkrun_cache_root() {
	printf '%s/sbxr/deps/libkrun\n' "${XDG_CACHE_HOME:-$HOME/.cache}"
}

libkrun_name() {
	case "$1" in
	darwin-*) printf 'libkrun.1.dylib\n' ;;
	linux-*) printf 'libkrun.so.1\n' ;;
	*) die "unsupported libkrun target: $1" ;;
	esac
}

require_libkrun_target() {
	case "$1" in
	darwin-arm64 | linux-amd64 | linux-arm64) ;;
	*) die "unsupported libkrun target: $1" ;;
	esac
}

cache_matches() {
	local dest="$1" want="$2" file_sum file_name got count=0

	[[ -f "$dest/.artifact-sha256" ]] || return 1
	[[ "$(<"$dest/.artifact-sha256")" == "$want" ]] || return 1
	[[ -f "$dest/PAYLOAD_SHA256SUMS" ]] || return 1

	while read -r file_sum file_name; do
		[[ -n "$file_sum" && -n "$file_name" ]] || return 1
		[[ -f "$dest/$file_name" ]] || return 1
		got="$(sha256_of "$dest/$file_name")"
		[[ "$got" == "$file_sum" ]] || return 1
		((count += 1))
	done <"$dest/PAYLOAD_SHA256SUMS"
	((count == 3))
}

select_libkrun() {
	local cache_root="$1" version="$2" target="$3" selection temp_link

	selection="$cache_root/current"
	mkdir -p "$selection"
	temp_link="$selection/.$target.$$"
	ln -s "../$version/$target" "$temp_link"
	[[ ! -e "$selection/$target" || -L "$selection/$target" ]] ||
		die "libkrun cache selection is not a symlink: $selection/$target"
	if [[ "$(uname -s)" == Darwin ]]; then
		mv -fh "$temp_link" "$selection/$target"
	else
		mv -fT "$temp_link" "$selection/$target"
	fi
}

acquire_libkrun_lock() {
	local cache_root="$1" version="$2" target="$3" file fd limit="${4:-120}" role="${5:-archive}"

	if [[ -z "$libkrun_lock_helper" ]]; then
		mkdir -p bin
		go build -o bin/sbxr-build ./cmd/sbxr-build
		libkrun_lock_helper="$PWD/bin/sbxr-build"
	fi

	file="$cache_root/.$version-$target.flock"
	# Keep each enclosing lock open when a nested operation acquires its own lock.
	case "$role" in
	producer)
		fd=7
		exec 7>"$file"
		;;
	checkout)
		fd=8
		exec 8>"$file"
		;;
	archive)
		fd=9
		exec 9>"$file"
		;;
	*) die "unknown libkrun lock role: $role" ;;
	esac
	if ! "$libkrun_lock_helper" flock --fd "$fd" --timeout "$limit"; then
		release_libkrun_lock "$role"
		die "failed to acquire libkrun cache lock: $file"
	fi
}

release_libkrun_lock() {
	# Closing this descriptor leaves inherited copies locked until their owners close them.
	case "${1:-archive}" in
	producer) exec 7>&- ;;
	checkout) exec 8>&- ;;
	archive) exec 9>&- ;;
	*) die "unknown libkrun lock role: $1" ;;
	esac
}

cleanup_libkrun_cache() {
	[[ -z "${stage_dir:-}" ]] || rm -rf -- "$stage_dir"
	release_libkrun_lock
	release_libkrun_lock checkout
	release_libkrun_lock producer
}

install_libkrun_archive() {
	local version="$1" target="$2" archive="$3" want="$4" source="$5"
	local cache_root dest lib actual name old_dest

	cache_root="$(libkrun_cache_root)"
	dest="$cache_root/$version/$target"
	lib="$(libkrun_name "$target")"
	mkdir -p "$cache_root/$version"

	if cache_matches "$dest" "$want"; then
		select_libkrun "$cache_root" "$version" "$target"
		printf 'libkrun: source: verified cache populated from %s\n' "$source" >&2
		printf '%s\n' "$dest"
		return
	fi

	acquire_libkrun_lock "$cache_root" "$version" "$target"
	if cache_matches "$dest" "$want"; then
		select_libkrun "$cache_root" "$version" "$target"
		release_libkrun_lock
		printf 'libkrun: source: verified cache populated from %s\n' "$source" >&2
		printf '%s\n' "$dest"
		return
	fi

	actual="$(sha256_of "$archive")"
	[[ "$actual" == "$want" ]] || die "checksum mismatch for $archive: got $actual, want $want"

	stage_dir="$(mktemp -d "$cache_root/$version/.stage-$target.XXXXXX")"
	tar -xzf "$archive" -C "$stage_dir" -- "$lib" LICENSE libkrun.h
	for name in "$lib" LICENSE libkrun.h; do
		[[ -f "$stage_dir/$name" ]] || die "libkrun archive is missing $name"
		printf '%s  %s\n' "$(sha256_of "$stage_dir/$name")" "$name"
	done >"$stage_dir/PAYLOAD_SHA256SUMS"
	printf '%s\n' "$want" >"$stage_dir/.artifact-sha256"
	printf '%s\n' "$source" >"$stage_dir/.source"

	old_dest=""
	if [[ -e "$dest" || -L "$dest" ]]; then
		old_dest="$cache_root/$version/.replaced-$target.$$"
		mv "$dest" "$old_dest"
	fi
	mv "$stage_dir" "$dest"
	stage_dir=""
	[[ -z "$old_dest" ]] || rm -rf -- "$old_dest"
	select_libkrun "$cache_root" "$version" "$target"
	release_libkrun_lock

	printf 'libkrun: source: %s\n' "$source" >&2
	printf '%s\n' "$dest"
}
