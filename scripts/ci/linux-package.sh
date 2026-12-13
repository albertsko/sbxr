#!/usr/bin/env bash
set -euo pipefail

# Check both cold builds and restored files against the same reviewed inputs.
printf '%s  bin/libkrun.LICENSE\n' "$LIBKRUN_LICENSE_SHA256" | sha256sum -c -
export LINUX_KERNEL_SHA256="$LOCAL_KERNEL_LINUX_AMD64_SHA256"
export LINUX_LIBKRUN_SHA256="$LOCAL_LIBKRUN_LINUX_AMD64_SHA256"

mise run package-linux
