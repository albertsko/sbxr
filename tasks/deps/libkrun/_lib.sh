#!/usr/bin/env bash

stage_dir=""
lock_dir=""
lock_held=false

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

acquire_libkrun_guard() {
	local guard="$1" limit="$2" attempts=0

	# Never reclaim the mutation guard: an interrupted mutation must fail closed.
	while ! mkdir "$guard" 2>/dev/null; do
		((attempts += 1))
		((attempts <= limit)) || die "timed out waiting for libkrun lock guard: $guard"
		sleep 1
	done
}

acquire_libkrun_lock() {
	local cache_root="$1" version="$2" target="$3" attempts=0 owner guard pid limit="${4:-120}"

	lock_held=false
	lock_dir="$cache_root/.$version-$target.lock"
	pid=${BASHPID:-}
	[[ -n "$pid" ]] || pid=$(exec sh -c 'printf "%s\n" "$PPID"')
	guard="$lock_dir.guard"
	while :; do
		acquire_libkrun_guard "$guard" "$limit"
		owner=""
		{ read -r owner <"$lock_dir/pid"; } 2>/dev/null || owner=""
		if [[ "$owner" =~ ^[0-9]+$ ]] && ! kill -0 "$owner" 2>/dev/null; then
			rm -rf -- "$lock_dir"
		fi

		if mkdir "$lock_dir" 2>/dev/null; then
			printf '%s\n' "$pid" >"$guard/pid"
			mv "$guard/pid" "$lock_dir/pid"
			lock_held=true
		fi
		rmdir "$guard"
		[[ "$lock_held" == false ]] || return 0

		((attempts += 1))
		((attempts <= limit)) || die "timed out waiting for libkrun cache lock: $lock_dir"
		sleep 1
	done
}

release_libkrun_lock() {
	local owner guard pid

	if [[ "${lock_held:-false}" == true ]]; then
		pid=${BASHPID:-}
		[[ -n "$pid" ]] || pid=$(exec sh -c 'printf "%s\n" "$PPID"')
		guard="$lock_dir.guard"
		acquire_libkrun_guard "$guard" 120
		owner=""
		{ read -r owner <"$lock_dir/pid"; } 2>/dev/null || owner=""
		[[ "$owner" != "$pid" ]] || rm -rf -- "$lock_dir"
		rmdir "$guard"
	fi
	lock_held=false
	lock_dir=""
}

cleanup_libkrun_cache() {
	[[ -z "${stage_dir:-}" ]] || rm -rf -- "$stage_dir"
	release_libkrun_lock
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
