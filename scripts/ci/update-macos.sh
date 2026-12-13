#!/usr/bin/env bash
set -euo pipefail

uname -smr
sw_vers
test "$(sysctl -n kern.hv_support)" = 1
export LOCAL_KERNEL_SHA256 LOCAL_LIBKRUN_SHA256
LOCAL_KERNEL_SHA256=$(shasum -a 256 bin/kernel-lts/Image | cut -d ' ' -f1)
LOCAL_LIBKRUN_SHA256=$(shasum -a 256 bin/libkrun.dylib | cut -d ' ' -f1)
export LOCAL_KERNEL_VERSION="update-$LOCAL_KERNEL_SHA256"
export LOCAL_LIBKRUN_VERSION="update-$LOCAL_LIBKRUN_SHA256"
tasks/package
tasks/package-check

work=$(mktemp -d "$PWD/bin/smoke.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
tar -xzf bin/package/sbxr-darwin-arm64.tar.gz -C "$work"
export SBXR_E2E_BINARY="$work/sbxr/bin/sbxr"
export SBXR_TEST_LIBKRUN="$work/sbxr/libexec/sbxr/libkrun.dylib"
cat "$work/sbxr/libexec/sbxr/manifest.json"
tests=$(go run ./cmd/sbxr-suites select smoke)
go test -count=1 -json -run "$tests" ./internal/host/vm ./e2e |
	tee "$work/results.jsonl" |
	jq -jr 'select(.Action == "output") | .Output'
go run ./cmd/sbxr-suites verify smoke "$work/results.jsonl"
