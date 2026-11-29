# sbxr keychain helper v1

`darwin-arm64/sbxr-keychain-helper` is the byte-pinned v1 artifact with the Go linker's ad hoc signature.

- Protocol: `1`
- SHA-256: `a183b9da44bf47996f4b77ecc6f41717403bbb738808705fffc5e2431526f252`

Routine sbxr builds copy these exact bytes. They do not rebuild or re-sign the helper. Reproducible helper builds use pinned Go 1.27.4, `CGO_ENABLED=0`, `-trimpath`, `-buildvcs=false`, and `-ldflags='-s -w -buildid='`. Change the helper only through the isolated hosted macOS identity-transition workflow, assign a new helper version, and update the pinned build configuration after review.

The artifact is release eligible only when the hosted macOS workflow independently reproduces the exact bytes and passes the installed identity gates.
