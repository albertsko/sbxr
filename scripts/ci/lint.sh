#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

hk validate --deny-warnings
tasks/fmt --check
tasks/vet
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go vet -tags=vm ./...
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go vet -tags=vm ./...
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go vet -tags=vm ./...
tasks/lint # Includes jactionlint through hk.

scripts/ci/deps-cache-key-test.sh
scripts/ci/guest-tools-sources-test.sh
scripts/ci/check-e2e-shards.sh
scripts/ci/check-e2e-shards-test.sh
scripts/ci/workflow-rules.sh
scripts/ci/workflow-rules-test.sh
scripts/ci/hygiene.sh
scripts/ci/test-hygiene.sh
scripts/ci/libkrun-verify-linux-test.sh
scripts/ci/libkrun-lock-test.sh
scripts/ci/image-test.sh
scripts/ci/image-scripts-test.sh
scripts/ci/image-workflow-test.sh
mise exec -- goreleaser check
scripts/ci/collect-notices-test.sh
scripts/ci/release-assemble-test.sh
scripts/ci/release-scripts-test.sh
scripts/ci/release-workflow-test.sh
scripts/ci/release-smoke-vm-test.sh
