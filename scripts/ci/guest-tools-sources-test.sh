#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
repo=$PWD
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
mkdir "$temp/shim"
cat >"$temp/shim/curl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
while [[ $1 != -o ]]; do shift; done
printf fixture >"$2"
SH
chmod +x "$temp/shim/curl"
export PATH="$temp/shim:$PATH"
export GUEST_CRUN_VERSION=1 GUEST_E2FSPROGS_VERSION=2 GUEST_ARGP_STANDALONE_VERSION=3
sum=$(printf fixture | shasum -a 256 | cut -d ' ' -f1)
export GUEST_CRUN_SHA256=$sum GUEST_E2FSPROGS_SHA256=$sum GUEST_ARGP_STANDALONE_SHA256=$sum
if ! bash "$repo/scripts/ci/guest-tools-sources.sh" "$temp/sources" >"$temp/output" 2>&1; then
	cat "$temp/output" >&2
	exit 1
fi
for file in crun-1.tar.gz e2fsprogs-2.tar.xz argp-standalone-3.tar.gz; do
	[[ $(cat "$temp/sources/$file") == fixture ]]
done
for variable in GUEST_CRUN_SHA256 GUEST_E2FSPROGS_SHA256 GUEST_ARGP_STANDALONE_SHA256; do
	mkdir "$temp/$variable"
	if env "$variable=0000000000000000000000000000000000000000000000000000000000000000" \
		bash "$repo/scripts/ci/guest-tools-sources.sh" "$temp/$variable" >"$temp/output" 2>&1; then
		echo "FAIL: accepted $variable mismatch" >&2
		exit 1
	fi
	case "$variable" in
	GUEST_CRUN_SHA256) file=crun-1.tar.gz ;;
	GUEST_E2FSPROGS_SHA256) file=e2fsprogs-2.tar.xz ;;
	GUEST_ARGP_STANDALONE_SHA256) file=argp-standalone-3.tar.gz ;;
	esac
	if [[ -f "$temp/$variable/$file" ]]; then
		echo "FAIL: published unverified $file" >&2
		exit 1
	fi
	[[ -z $(find "$temp/$variable" -name '.download.*' -print) ]]
	printf 'known-good' >"$temp/$variable/$file"
	if env "$variable=0000000000000000000000000000000000000000000000000000000000000000" \
		bash "$repo/scripts/ci/guest-tools-sources.sh" "$temp/$variable" >"$temp/output" 2>&1; then
		echo "FAIL: accepted replacement $variable mismatch" >&2
		exit 1
	fi
	[[ $(cat "$temp/$variable/$file") == known-good ]]
	[[ -z $(find "$temp/$variable" -name '.download.*' -print) ]]
done
echo 'guest-tools-sources-test: PASS'
