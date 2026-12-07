# VM archives

Stop a VM, export it to one file, and import it under a new name:

```sh
sbxr vm stop project
sbxr vm export project "project backup.tar.zst"
sbxr vm import "project backup.tar.zst" restored
sbxr vm start restored
```

Export and import read local state directly. Neither command needs a running daemon,
a native service unit, an OCI registry, a blob cache, a guest boot, or a secret store.
They keep the common command upgrade preflight. If that preflight fails, the command
prints the upgrade diagnostic and continues with the offline operation.
Successful export and import leave stdout empty.

The VM must be stopped. Export holds the VM's disk lock for the entire operation.
A missing control socket does not prove that the VM is stopped. If the lock is busy,
stop the VM and retry. A forced stop provides only the normal disk recovery contract.
Export does not promise snapshot consistency after an unclean stop.

## Format and compatibility

The file contains a zstd-compressed GNU tar stream with exactly three regular members,
each appearing once: `manifest.json`, `vm.json`, and `disk.raw`.
The manifest records the archive version, boot ABI, host architecture, logical sizes,
and SHA-256 digests of the config and disk. SHA-256 detects corruption, not authenticity.
Only import archives from a source you trust before choosing to start their VMs.
Import verifies the archive without running the disk. Starting the VM is a separate,
explicit action.

Import requires the same architecture (`arm64` or `amd64`) and the supported boot ABI.
There is no cross-architecture conversion, live migration, or snapshot support.
The manifest is limited to 64 KiB, the config to 1 MiB, and the logical disk to 1 TiB.
The zstd window is limited to 8 MiB, with a 64 MiB decoder memory bound.
Import rejects extra members, duplicate members, links, tar extension records,
invalid paths, oversized members, truncated streams, and digest or size mismatches.
Import restores zero regions as sparse holes while preserving the logical disk bytes.

## Logical size and sparse disks

Export and import each stream the full logical disk, including holes. Their read,
hashing, and compression cost grows with logical size, even when the disk has few
allocated blocks. Export reads the disk once while computing its digest and writing
the compressed stream. Import reads that stream once while checking the digest and
restoring holes. Neither command hashes only allocated extents.

Sparse allocation depends on the destination filesystem. Zero regions become holes,
but allocation granularity can change the allocated byte count. The archive's size
also depends on the disk's contents. A small archive does not imply a short transfer.

On 2026-12-07, the [64 GiB sparse fixture](../e2e/vm/archive_sparse_test.go) passed on macOS arm64 with APFS. Export took
36.58 seconds and import took 36.65 seconds. The disk had 49,152 allocated bytes before
export and 36,864 after import. The archive was 7,340,637 bytes. Independent SHA-256
hashes of all 68,719,476,736 logical bytes matched. These are measurements from one
run, not timing guarantees for other hosts. The complete sparse test took 129.82
seconds, including independent full-disk reads for verification.

Build the signed executable and payload, then reproduce the sparse check with:

```sh
SBXR_GUEST_TOOLS_SKIP_TESTS=1 timeout 45m mise run build
SBXR_E2E=1 timeout 30m mise exec -- go test -count=1 -timeout 25m -v ./e2e/vm -run '^TestArchiveSparse64GiB$'
```

The test logs the platform, filesystem type, transfer times, logical size, archive
size, and allocated bytes. Each archive command has a five-minute deadline. The
test requires matching logical hashes, intact sentinel blocks, and restored
allocation below 1 GiB. Normal unit runs skip this 64 GiB scan. The existing VM
shard runs it in explicit e2e mode. An APFS or ext4 gate remains pending when the
reported filesystem is different. Linux/ext4 evidence must come from a passing
Linux VM shard on the tested commit.

## Imported configuration and sensitive data

Import preserves saved ports, DNS settings, and image process configuration, including
the entrypoint, arguments, environment, user, and working directory. The disk includes
the installed image and workload data, so boot does not need to pull the image again.
Import disables autostart and removes every credential rule, even when a secret with
the same name exists locally. Import never reads a secret backend.

After publication, import prints one diagnostic per dropped host in sorted order:

```text
Dropped credential rule for api.example; re-add with sbxr vm cred add restored --host api.example --secret SECRET
```

`SECRET` is a placeholder for a chosen local secret name. Re-add only the rules you
want, then start the VM explicitly.

Export selects only the three archive members. It excludes host secrets, CA private
keys, console logs, runtime sockets, and cache files. The disk and image environment
can still contain data written by the user or workload, including sensitive data.
The archive preserves bytes. It does not scrub guest data.

## Publication and recovery

Export never replaces an existing destination, including a symlink. Import never
replaces an existing VM. Each operation writes to a private temporary location,
verifies or completes the contents, and publishes them exclusively. Managed
directories have mode `0700` and files have mode `0600`. State lives under
`$XDG_STATE_HOME/sbxr`, or `~/.local/state/sbxr` by default, on both supported OSes.

Cancellation or an error before publication leaves no completed destination and
normally removes the temporary contents. A process crash can leave an export file
named `.sbxr-export-*` in the destination directory or an import directory named
`.NAME.stage-*` under the state's `vms` directory. After confirming the operation
has ended, remove its abandoned temporary contents and retry. Keep stable lock
files in place.

If a final directory sync fails after publication, the complete archive or VM is
already visible, but its durability is uncertain. Import still prints dropped-rule
diagnostics for that published VM. If writing those diagnostics fails, import reports
that the VM was imported. Inspect the destination before retrying. Do not treat either
error as a rollback or overwrite the published result. After a crash, inspect whether
the complete destination exists before choosing a new destination or retrying.
