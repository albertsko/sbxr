#!/usr/bin/env bash
# Helpers shared by the libkrun build scripts. Source scripts/_lib.sh first.

require_env() {
	local name

	for name in "$@"; do
		[[ -n "${!name:-}" ]] || die "$name is not set. Run this through mise, which reads it from mise.toml."
	done
}

# Prints the build target of this host, for example darwin-arm64.
host_target() {
	local os arch

	case "$(uname -s)" in
	Darwin) os=darwin ;;
	Linux) os=linux ;;
	*) die "unsupported OS: $(uname -s)" ;;
	esac

	case "$(uname -m)" in
	arm64 | aarch64) arch=arm64 ;;
	x86_64 | amd64) arch=amd64 ;;
	*) die "unsupported architecture: $(uname -m)" ;;
	esac

	[[ "$os-$arch" != darwin-amd64 ]] || die "darwin-amd64 is not a supported target"
	printf '%s-%s\n' "$os" "$arch"
}

validate_target() {
	local target="$1" host="$2"
	case "$target" in
	darwin-arm64) [[ "$host" == darwin-arm64 ]] || die "darwin-arm64 requires a Darwin arm64 host" ;;
	linux-amd64 | linux-arm64) [[ "$host" == linux-* ]] || die "$target requires a Linux host" ;;
	*) die "unsupported target: $target" ;;
	esac
}

sha256_of() {
	if command -v sha256sum >/dev/null; then
		sha256sum -- "$1" | cut -d ' ' -f 1
		return
	fi
	shasum -a 256 -- "$1" | cut -d ' ' -f 1
}

verify_sha256() {
	local file="$1" want="$2" got

	got="$(sha256_of "$file")"
	[[ "$got" == "$want" ]] || die "checksum mismatch for $file: got $got, want $want"
}

download() {
	local url="$1" file="$2"

	curl --fail --silent --show-error --location --retry 3 --proto '=https' --tlsv1.2 -o "$file" -- "$url"
}
