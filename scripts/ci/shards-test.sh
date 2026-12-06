#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT

go -C e2e list . >"$work/want"
SBXR_E2E_SHARD=core tasks/test-e2e --list-packages >"$work/got"
diff "$work/want" "$work/got"
go -C e2e list ./cmd/... ./internal/... >"$work/want"
SBXR_E2E_SHARD=helpers tasks/test-e2e --list-packages >"$work/got"
diff "$work/want" "$work/got"

mkdir -p "$work/bin"
cat >"$work/bin/mise" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$CALLS"
printf 'prepare=%s\n' "${SBXR_VM_PREPARE_ONLY:-}" >>"$CALLS"
EOF
chmod +x "$work/bin/mise"
export PATH="$work/bin:$PATH"
export CALLS="$work/calls"
export GITHUB_OUTPUT="$work/output"
export GITHUB_RUN_ID=123 GITHUB_RUN_ATTEMPT=2

scripts/ci/image.sh key
grep -qx 'key=image-linux-amd64-123-2' "$GITHUB_OUTPUT"
GITHUB_RUN_ID=124 scripts/ci/image.sh key
grep -qx 'key=image-linux-amd64-124-2' "$GITHUB_OUTPUT"
scripts/ci/image.sh build
grep -qx 'run image:build --arch amd64' "$CALLS"
scripts/ci/image.sh vm
grep -qx 'run test:vm' "$CALLS"
grep -qx 'prepare=1' "$CALLS"

SBXR_VM_PACKAGES=./not-a-vm-package tasks/test-vm >"$work/error" 2>&1 && exit 1
grep -q 'unknown VM package' "$work/error"
SBXR_E2E_SHARD=unknown scripts/ci/e2e.sh >"$work/error" 2>&1 && exit 1
grep -q 'unknown e2e shard' "$work/error"

export REAL_GO
REAL_GO="$(command -v go)"
cat >"$work/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [[ "$*" == "-C e2e run ./cmd/sbxr-e2e-shards matrix" ]]; then
	exit 42
fi
exec "$REAL_GO" "$@"
EOF
chmod +x "$work/bin/go"
export GITHUB_OUTPUT="$work/failed-matrix-output"
: >"$GITHUB_OUTPUT"
result=0
scripts/ci/e2e.sh coverage >"$work/error" 2>&1 || result=$?
if [[ "$result" != 42 || -s "$GITHUB_OUTPUT" ]]; then
	printf 'failing matrix producer: expected exit 42 and no matrix, got exit %s\n' "$result" >&2
	exit 1
fi
printf 'shards-test: PASS\n'
