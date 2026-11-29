# sbxr keychain helper v2

Version 2 replaces the Go linker's `a.out` signature identifier with `dev.sbxr.keychain-helper`. The protocol remains `1`. The new helper has a different identity. If an existing item authorized v1, the owner must authorize v2 outside sbxr. sbxr never requests approval or changes access controls.

`packaging/build-keychain-helper` builds with Go 1.27.4. A source overlay changes the identifier literal in the Go Mach-O linker. That linker emits the final ad hoc signature in one pass. There is no second signature from a host-specific signing tool. The final SHA-256 is `4902dcc0a20c961828b320879c4a2dd5feb1b6825a9cfd5a8f4088ce6ed5e188`. Routine installations copy the pinned bytes without signing them again. Hosted macOS CI must reproduce the pin and pass the installed identity gates before release.
