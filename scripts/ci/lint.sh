#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."

hk validate --deny-warnings
tasks/fmt --check
tasks/schema/check
tasks/vet
tasks/lint # Includes jactionlint through hk.

scripts/ci/workflow-rules.sh .github/workflows/check.yml # Task 12 expands this to every workflow.
scripts/ci/workflow-rules-test.sh
scripts/ci/hygiene.sh
