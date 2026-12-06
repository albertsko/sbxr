#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
[[ -f scripts/ci/release-payload.sh ]] || {
	echo 'FAIL: missing fresh release producer'
	exit 1
}
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/scripts/ci" "$tmp/bin"
cp scripts/ci/release-payload.sh "$tmp/scripts/ci/"
cat >"$tmp/bin/mise" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ $* == "run image:build --arch arm64 --kernel-dir $PWD/release-kernel --out $PWD/release-image --release" ]]
[[ ! -e release-image ]]
mkdir -p release-image/linux-arm64/sources
printf root >release-image/linux-arm64/root.ext4
printf source >release-image/linux-arm64/sources/fixture
printf manifest >release-image/linux-arm64/packages.tsv
SH
chmod +x "$tmp/bin/mise"
export PATH="$tmp/bin:$PATH"
bash "$tmp/scripts/ci/release-payload.sh" arm64
tar -tf "$tmp/image-arm64.tar" >"$tmp/files"
grep -Fxq linux-arm64/root.ext4 "$tmp/files"
grep -Fxq linux-arm64/sources/fixture "$tmp/files"
grep -Fxq linux-arm64/packages.tsv "$tmp/files"
if bash "$tmp/scripts/ci/release-payload.sh" arm64; then
	echo 'FAIL: reused output'
	exit 1
fi
if bash "$tmp/scripts/ci/release-payload.sh" all; then
	echo 'FAIL: foreign architecture'
	exit 1
fi
echo 'release-payload-test: PASS'
