# Release packaging

GoReleaser builds three archives with the same install layout:

```text
bin/sbxr
libexec/sbxr/
```

The release runner uses `rcodesign` to add an ad-hoc signature and `packaging/entitlements.plist` to the Darwin daemon before GoReleaser creates archives and checksums.

The macOS keychain helper is a separately versioned artifact under `packaging/keychain-helper/`. Its version, protocol, and final signed digest are pinned in `mise.toml`. `tasks/keychain-helper` verifies and copies those exact bytes into development and release layouts. Routine sbxr builds and releases never rebuild, re-sign, or resolve the helper through `PATH`.

If the Linux `rcodesign` candidate fails the [Apple Silicon gate](../docs/measurements/stage6/release/apple-silicon.md), attribute the failure first. A native fallback requires owner approval after a focused signing repair proves infeasible. It creates a new candidate. Rerun all digest-bound gates. The native signer uses:

```sh
codesign --force --sign - --entitlements packaging/entitlements.plist <binary>
codesign --verify --strict <binary>
```

Sign after the final Go build and before archive checksums. Never replace a binary inside an archive after checksums exist.

## Homebrew and Linux installation

`mise run release:formula VERSION DARWIN_SHA256` renders the future macOS arm64 formula. Use only temporary local taps in Stage 6. On disposable macOS, `mise run release:check-upgrade OLD_VERSION OLD_ARCHIVE OLD_SHA NEW_VERSION NEW_ARCHIVE NEW_SHA` runs the real Homebrew installer and checks both kegs against their archives and the helper pin. It requires `SBXR_DISPOSABLE_BREW=1`, a writable Homebrew prefix and no existing `sbxr` keg. Never use it against a person's active installation.

Pass `previous_run` and `previous_sha` on manual dispatch, or use existing `SBXR_PREVIOUS_CANDIDATE_RUN` and `SBXR_PREVIOUS_DARWIN_SHA256` repository variables. Both identify an actual older archive. Without either value, a branch run rehearses two keg versions using the current archive. This checks installer behavior, not compatibility with a previous release. A tagged run fails without an actual previous candidate.

On Linux, select the archive matching the installed OS architecture. Verify its SHA-256 against the trusted candidate record, then extract under a new, user-owned prefix and add its `bin` directory to `PATH`. The user must already have read/write access to `/dev/kvm`. The installer does not change privileges.

## Candidate and promotion rehearsal

The read-only `Release candidate` workflow assembles once on Linux, verifies archive members against the final binaries and staged payloads, and stores the archives, checksums, formula and `record.json` as one `candidate` artifact. A push to `stage1/sbxr` or a manual branch run produces an engineering snapshot, not a promotable release. Boot gates use the downloaded archives, not files rebuilt from the same commit.

For an annotated release tag, run `Verify release promotion (no publication)` at the same tag. Supply the successful run ID, independently verified `record.json` SHA-256 and approved receipts. The workflow requires a `release-promotion` environment. Configure required reviewers before enabling it. For each target and gate in `check-receipts.py`, supply an object like:

```json
{
  "darwin_arm64": {
    "physical-boot": {
      "archive_sha256": "<64 hex characters>",
      "result": "pass",
      "evidence": "https://example.invalid/replace-with-immutable-evidence",
      "evidence_sha256": "<SHA-256 of the reviewed evidence>"
    }
  }
}
```

Reviewers must inspect the referenced evidence and confirm each result and digest. The validator checks receipt fields, not the truth of an external report. A missing gate fails closed. The rehearsal neither builds nor publishes. Actual publication requires separate owner approval.
