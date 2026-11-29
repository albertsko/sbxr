# sbxr keychain helper v2

Version 2 replaces the Go linker's `a.out` signature identifier with `dev.sbxr.keychain-helper`. The protocol remains `1`. The new helper has a different identity. If an existing item authorized v1, the owner must authorize v2 outside sbxr. sbxr never requests approval or changes access controls.

`packaging/build-keychain-helper` builds with Go 1.27.4 and explicitly signs the executable ad hoc without a timestamp. The final SHA-256 is `ed72c29ab858c5f768d332bd23b9ee7f29212c333b48016155bdd66da4fb2ee2`. Routine installations copy the pinned bytes without signing them again. Hosted macOS CI must reproduce the pin and pass the installed identity gates before release.
