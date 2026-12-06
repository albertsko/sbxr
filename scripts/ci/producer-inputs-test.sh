#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
[[ -f scripts/ci/producer-key.sh ]] || {
	echo 'FAIL: missing real-input producer key' >&2
	exit 1
}
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/repo" "$tmp/bin"
cp -R scripts tasks patches internal cmd go.mod go.sum mise.toml e2e "$tmp/repo/"
for tool in uname clang ld rustc go xcrun sw_vers; do
	cat >"$tmp/bin/$tool" <<'SH'
#!/usr/bin/env bash
[[ ${FIXTURE_TOOLCHAIN:-} != unknown ]] || exit 1
case "${0##*/}:$*" in
uname:-s) echo Darwin ;;
uname:-m) echo arm64 ;;
*) echo "${FIXTURE_TOOLCHAIN:-fixture-1}" ;;
esac
SH
	chmod +x "$tmp/bin/$tool"
done
export PATH="$tmp/bin:$PATH"
export MISE_TRUSTED_CONFIG_PATHS="$tmp/repo"
cd "$tmp/repo"
key() { bash scripts/ci/producer-key.sh "$@"; }
for producer in kernel libkrun; do
	target=arm64
	[[ $producer != libkrun ]] || target=darwin-arm64
	base=$(key "$producer" "$target")
	[[ $base =~ ^[0-9a-f]{64}$ ]]
	[[ $(key "$producer" "$target") == "$base" ]]
	[[ $(FIXTURE_TOOLCHAIN=fixture-2 key "$producer" "$target") != "$base" ]]
	if FIXTURE_TOOLCHAIN=unknown key "$producer" "$target" >"$tmp/key"; then
		echo 'FAIL: unidentified toolchain accepted'
		exit 1
	fi
	[[ ! -s "$tmp/key" ]]
	other=amd64
	[[ $producer != libkrun ]] || other=linux-arm64
	[[ $(key "$producer" "$other") != "$base" ]]
	inputs="go.mod internal/build/kernel/config.go scripts/guest-kernel/source-pin.sh scripts/guest-kernel/config/arm64.defconfig"
	[[ $producer != libkrun ]] || inputs="go.mod internal/host/vmm/symbols.go scripts/libkrun/inputs.sh patches/libkrun/0001-disable-implicit-libkrunfw-lookup.patch"
	for input in $inputs; do
		cp "$input" "$tmp/original"
		printf '\n# change\n' >>"$input"
		[[ $(key "$producer" "$target") != "$base" ]] || {
			echo "FAIL: skipped $input"
			exit 1
		}
		cp "$tmp/original" "$input"
	done
	cp mise.toml "$tmp/mise"
	sed 's/^go = .*/go = "0.0.0"/' "$tmp/mise" >mise.toml
	[[ $(key "$producer" "$target") != "$base" ]]
	sed 's/^perl = .*/perl = "0.0.0"/' "$tmp/mise" >mise.toml
	[[ $(key "$producer" "$target") == "$base" ]]
	cp "$tmp/mise" mise.toml
	if [[ $producer == libkrun ]]; then
		sed 's/^rust = .*/rust = "0.0.0"/' "$tmp/mise" >mise.toml
		[[ $(key "$producer" "$target") != "$base" ]]
		cp "$tmp/mise" mise.toml
	fi
done
echo 'producer-inputs-test: PASS'
