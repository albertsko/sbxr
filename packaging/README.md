# Release packaging

GoReleaser builds three archives with the same install layout:

```text
bin/sbxr
libexec/sbxr/
```

The release runner uses `rcodesign` to add an ad-hoc signature and `packaging/entitlements.plist` to the Darwin binary before GoReleaser creates archives and checksums.

If the Linux `rcodesign` result fails the Apple Silicon release gate, run the same release assembly on a native Apple Silicon runner. `packaging/sign-darwin` automatically uses:

```sh
codesign --force --sign - --entitlements packaging/entitlements.plist <binary>
codesign --verify --strict <binary>
```

Sign after the final Go build and before archive checksums. Never replace a binary inside an archive after checksums exist.

`packaging/homebrew/sbxr.rb.tmpl` is the source template for the maintained tap. Render `Version` without a leading `v` and set `DarwinArm64SHA256` to the published archive checksum.
