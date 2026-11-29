# sbxr keychain helper v1

`darwin-arm64/sbxr-keychain-helper` is the byte-pinned ad hoc signed v1 artifact.

- Protocol: `1`
- Identifier: `dev.sbxr.keychain-helper`
- SHA-256: `fad3332244f621a7579dd44db75c75fdbc3ac3d71787486a87fecfb9d44a2ba6`

Routine sbxr builds copy these exact bytes. They do not rebuild or re-sign the helper. Change the helper only through the isolated hosted macOS identity-transition workflow, assign a new helper version, and update the pinned build configuration after review.

The artifact is release eligible only when the hosted macOS workflow independently reproduces the exact bytes and passes the installed identity gates.
