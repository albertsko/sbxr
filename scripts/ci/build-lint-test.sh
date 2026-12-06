#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/scripts/ci" "$tmp/tasks/schema" "$tmp/bin"
cp scripts/ci/build.sh scripts/ci/lint.sh "$tmp/scripts/ci/"
export FIXTURE="$tmp"
cat >"$tmp/bin/go" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 != env ]] || { echo linux; exit 0; }
[[ $1 == build ]] || exit 0
[[ ${CGO_ENABLED:-} == 0 && $2 == -o && -d $3 && $4 == ./cmd/sbxr ]] || exit 1
printf '%s/%s\n' "$GOOS" "$GOARCH" >>"$FIXTURE/links"
STUB
cat >"$tmp/bin/noop" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "${0##*/}" >>"$FIXTURE/calls"
STUB
chmod +x "$tmp/bin/"*
for name in build release-check fmt vet lint schema/check; do
	cp "$tmp/bin/noop" "$tmp/tasks/$name"
done
for name in workflow-rules workflow-rules-test shards-test release-publish-test hygiene test-hygiene build-lint-test; do
	cp "$tmp/bin/noop" "$tmp/scripts/ci/$name.sh"
done
for name in release-snapshot-version-test verify-release-local-test producer-inputs-test release-verify-linux-test; do
	cp "$tmp/bin/noop" "$tmp/scripts/ci/$name.sh"
done
cp "$tmp/bin/noop" "$tmp/bin/hk"
cp "$tmp/bin/noop" "$tmp/scripts/ci/libkrun-verify-linux-test.sh"
cp "$tmp/bin/noop" "$tmp/scripts/ci/image-build-test.sh"
cp "$tmp/bin/noop" "$tmp/scripts/ci/image-sources-test.sh"
cp "$tmp/bin/noop" "$tmp/scripts/ci/image-handoff-test.sh"
cp "$tmp/bin/noop" "$tmp/scripts/ci/image-shard-test.sh"
cp "$tmp/bin/noop" "$tmp/scripts/ci/release-tag-test.sh"
cp "$tmp/bin/noop" "$tmp/scripts/ci/release-payload-test.sh"
cp "$tmp/bin/noop" "$tmp/scripts/ci/release-staging-test.sh"
cp "$tmp/bin/noop" "$tmp/scripts/ci/release-floor-test.sh"
export PATH="$tmp/bin:$PATH"
status=0
"$BASH" "$tmp/scripts/ci/build.sh"
printf 'linux/amd64\nlinux/arm64\ndarwin/arm64\n' >"$tmp/expected"
if [[ ! -f $tmp/links ]] || ! diff -u "$tmp/expected" "$tmp/links"; then
	echo 'FAIL: build links every shipping target with CGO disabled' >&2
	status=1
fi
"$BASH" "$tmp/scripts/ci/lint.sh"
if ! grep -qx test-hygiene.sh "$tmp/calls"; then
	echo 'FAIL: lint runs hygiene regression fixtures' >&2
	status=1
fi
printf 'build-lint-test: status=%s\n' "$status"
exit "$status"
