#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/package/bin" "$tmp/package/libexec/sbxr"
printf 'exact host' >"$tmp/package/bin/sbxr"
printf 'exact library' >"$tmp/package/libexec/sbxr/libkrun.so.1"
tar -czf "$tmp/host.tar.gz" -C "$tmp/package" bin libexec
cat >"$tmp/bin/uname" <<'SH'
#!/usr/bin/env bash
echo 'Linux aarch64'
SH
cat >"$tmp/bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
while [[ $1 != -v ]]; do shift; done
dir=${2%:/candidate:ro}
[[ $(cat "$dir/bin/sbxr") == 'exact host' ]]
[[ $(cat "$dir/libexec/sbxr/libkrun.so.1") == 'exact library' ]]
[[ -s $dir/check-context.sh ]]
cat >/dev/null
touch "$FLOOR_CALLED"
SH
chmod +x "$tmp/bin/"*
export FLOOR_CALLED="$tmp/called"
sha=$(shasum -a 256 "$tmp/host.tar.gz" | cut -d ' ' -f 1)
PATH="$tmp/bin:$PATH" bash tasks/release/inspect-linux "$tmp/host.tar.gz" "$sha"
[[ -f $FLOOR_CALLED ]]
rm "$FLOOR_CALLED"
if PATH="$tmp/bin:$PATH" bash tasks/release/inspect-linux "$tmp/host.tar.gz" bad; then
	echo 'accepted wrong archive digest' >&2
	exit 1
fi
[[ ! -e $FLOOR_CALLED ]]
echo 'release-floor-test: PASS'
