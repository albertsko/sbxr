# sbxr keychain helper v2

Version 2 replaces the Go linker's `a.out` signature identifier with `dev.sbxr.keychain-helper`. The protocol remains `1`. The new helper has a different identity. If an existing item authorized v1, the owner must authorize v2 outside sbxr. sbxr never requests approval or changes access controls.

`packaging/build-keychain-helper` builds with Go 1.27.4. A source overlay changes the identifier literal in the Go Mach-O linker. That linker emits the final ad hoc signature in one pass. There is no second signature from a host-specific signing tool. The final SHA-256 is `d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27`. Routine installations copy the pinned bytes without signing them again. Hosted macOS CI must reproduce the pin and pass the installed identity gates before release.

## Parent directory trust

Each parent of the installed helper must be a real directory, not a symlink, owned by root or the owner of the
resolved `sbxr` executable, and not writable by others.
Group write access is allowed only for `admin` (GID 80), and only when the directory has no ACL.
This assumes Apple's default `sudoers` policy, which lets `admin` members act as root.
Other writable groups, including `wheel`, are rejected.
The ACL check applies only to the `admin` exception. Config paths still reject every group-writable parent.
