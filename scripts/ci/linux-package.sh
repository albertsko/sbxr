#!/usr/bin/env bash
set -euo pipefail

if [[ ${SBXR_RELEASED_COMPONENTS:-} == true ]]; then
	exec mise run package-linux
fi

# Check both cold builds and restored files against the same reviewed inputs.
mkdir -p bin/components
cp bin/rehearsal/components/kernel-amd64/vmlinux bin/components/
cp bin/rehearsal/components/libkrun-linux-amd64/libkrun.so bin/components/
cp bin/rehearsal/components/libkrun-linux-amd64/LICENSE bin/libkrun.LICENSE
printf '%s  bin/libkrun.LICENSE\n' "$LIBKRUN_LICENSE_SHA256" | sha256sum -c -
export LINUX_KERNEL_SHA256="$LOCAL_KERNEL_LINUX_AMD64_SHA256"
export LINUX_LIBKRUN_SHA256="$LOCAL_LIBKRUN_LINUX_AMD64_SHA256"

mise run package-linux
