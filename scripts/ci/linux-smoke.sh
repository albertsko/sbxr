#!/usr/bin/env bash
set -euo pipefail

# Identify this job's integration builds, not published component releases.
LINUX_KERNEL_SHA256=$(sha256sum bin/components/vmlinux | cut -d ' ' -f1)
LINUX_LIBKRUN_SHA256=$(sha256sum bin/components/libkrun.so | cut -d ' ' -f1)
export LINUX_KERNEL_SHA256 LINUX_LIBKRUN_SHA256

mise run package-linux
mise run acceptance-linux smoke
