#!/usr/bin/env bash
# Runs on native glibc Linux, including inside the floor-version test container.
set -euo pipefail
die() {
	printf 'Error: %s\n' "$1" >&2
	exit 1
}
[[ $# -eq 1 && "$1" == /* ]] || die "usage: check-context.sh <absolute-library>"
lib="$1"
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
cc -x c - -ldl -o "$tmp/context" <<'C'
#include <dlfcn.h>
#include <stdint.h>
int main(int argc, char **argv) {
    if (argc != 2) return 1;
    void *lib = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!lib) return 1;
    int32_t (*create)(void) = dlsym(lib, "krun_create_ctx");
    int32_t (*release)(uint32_t) = dlsym(lib, "krun_free_ctx");
    if (!create || !release) return 1;
    int32_t id = create();
    if (id < 0) return 1;
    return release((uint32_t)id) != 0;
}
C
LD_DEBUG=libs "$tmp/context" "$lib" >"$tmp/output" 2>"$tmp/loader" || die "context creation or release failed"
grep -Fq 'find library=libc.so.6' "$tmp/loader" || die "loader trace missing"
if grep -Fq 'find library=libkrunfw.so.5' "$tmp/loader"; then die "implicit firmware lookup"; fi
