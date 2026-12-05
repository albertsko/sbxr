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
if [[ "$*" == "run image:build --arch amd64 --print-dir" ]]; then
	printf '/cache/image/input-digest/linux-amd64\n'
	exit 0
fi
printf '%s\n' "$*" >>"$CALLS"
printf 'prepare=%s\n' "${SBXR_VM_PREPARE_ONLY:-}" >>"$CALLS"
EOF
chmod +x "$work/bin/mise"
export PATH="$work/bin:$PATH"
export CALLS="$work/calls"
export GITHUB_OUTPUT="$work/output"

scripts/ci/image.sh key
grep -qx 'key=image-linux-amd64-input-digest' "$GITHUB_OUTPUT"
scripts/ci/image.sh build
grep -qx 'run image:build --arch amd64' "$CALLS"
scripts/ci/image.sh vm
grep -qx 'run test:vm' "$CALLS"
grep -qx 'prepare=1' "$CALLS"

SBXR_VM_PACKAGES=./not-a-vm-package tasks/test-vm >"$work/error" 2>&1 && exit 1
grep -q 'unknown VM package' "$work/error"
SBXR_E2E_SHARD=unknown scripts/ci/e2e.sh >"$work/error" 2>&1 && exit 1
grep -q 'unknown e2e shard' "$work/error"
printf 'shards-test: PASS\n'
