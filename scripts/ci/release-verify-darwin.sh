#!/usr/bin/env bash
set -euo pipefail
# shellcheck disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../_lib.sh"
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
[[ $# == 1 ]] || die 'usage: release-verify-darwin.sh <candidate-dir>'
candidate=$(cd -- "$1" && pwd)
"$scripts/release-check-candidate.sh" "$candidate"
[[ $(uname -s) == Darwin && $(uname -m) == arm64 ]] || die 'requires Darwin arm64'
version=$(jq -r .version "$candidate/record.json")
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
tar -xzf "$candidate/sbxr_${version}_darwin_arm64.tar.gz" -C "$temp"
codesign --verify --strict "$temp/bin/sbxr"
codesign --display --entitlements :- "$temp/bin/sbxr" >"$temp/entitlements.plist"
[[ $(/usr/libexec/PlistBuddy -c 'Print :com.apple.security.hypervisor' "$temp/entitlements.plist") == true ]] ||
	die 'missing HVF entitlement'
printf '%s  %s\n' "$SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64" \
	"$temp/libexec/sbxr/sbxr-keychain-helper" | shasum -a 256 -c -
cc -x c - -o "$temp/load" <<'C'
#include <dlfcn.h>
int main(int argc, char **argv) {
    if (argc != 2) return 1;
    void *lib = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!lib) return 1;
    return dlclose(lib) != 0;
}
C
"$temp/load" "$temp/libexec/sbxr/libkrun.1.dylib"
[[ $("$temp/bin/sbxr" --version) == "sbxr version $version" ]] || die 'release version mismatch'
echo 'release-verify-darwin: PASS'
