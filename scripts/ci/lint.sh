#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

hk validate --deny-warnings
tasks/fmt --check
tasks/schema/check
tasks/vet
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go vet -tags=vm ./...
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go vet -tags=vm ./...
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go vet -tags=vm ./...
tasks/lint # Includes jactionlint through hk.

scripts/ci/workflow-rules.sh
scripts/ci/workflow-rules-test.sh
scripts/ci/shards-test.sh
scripts/ci/release-publish-test.sh
scripts/ci/hygiene.sh
scripts/ci/test-hygiene.sh
bash scripts/ci/image-build-test.sh
bash scripts/ci/image-sources-test.sh
bash scripts/ci/image-handoff-test.sh
bash scripts/ci/image-shard-test.sh
scripts/ci/build-lint-test.sh
scripts/ci/release-snapshot-version-test.sh
scripts/ci/verify-release-local-test.sh
scripts/ci/producer-inputs-test.sh
bash scripts/ci/release-tag-test.sh
bash scripts/ci/release-payload-test.sh
bash scripts/ci/release-staging-test.sh
bash scripts/ci/release-floor-test.sh
scripts/ci/release-verify-linux-test.sh
scripts/ci/libkrun-verify-linux-test.sh
