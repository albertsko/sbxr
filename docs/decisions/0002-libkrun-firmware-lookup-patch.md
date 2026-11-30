# 0002: Patch libkrun to disable the libkrunfw lookup

Status: accepted.

## Problem

libkrun `v1.19.8` opens libkrunfw by bare file name every time a caller creates a context, even when the caller boots an external kernel.

The code is in [`src/libkrun/src/lib.rs`](https://github.com/libkrun/libkrun/blob/c4d283c233bc0ae1993c289ec2a1b4da2242f1f8/src/libkrun/src/lib.rs):

- Lines 79-87 define `KRUNFW_NAME` as `libkrunfw.so.5` on Linux and `libkrunfw.5.dylib` on macOS.
- Lines 118-119 define `static KRUNFW: LazyLock<Option<libloading::Library>>`. Its initializer calls `libloading::Library::new(KRUNFW_NAME)`.
- `KrunfwBindings::load_bindings` (line 133) forces that initializer, and `KrunfwBindings::new` (line 149) calls `load_bindings`.
- `krun_create_ctx` (lines 548-554) calls `KrunfwBindings::new()` before the caller can call `krun_set_kernel`.

A bare file name makes the dynamic loader search the current directory (macOS) and the loader search paths (`LD_LIBRARY_PATH`, `DYLD_LIBRARY_PATH`, `DYLD_FALLBACK_LIBRARY_PATH`, the default system directories). When a library with that name exists in any of those places, the loader runs its constructors inside the `sbxr __vm` process. A failed load only makes the result `None`. It does not stop the search.

`PROMPT.md` (Architecture) requires that sbxr loads libraries only by absolute path, never searches `PATH`, and never takes library paths from the environment, "because a library path runs code". sbxr loads libkrun by absolute path, but libkrun then performs this bare-name lookup on its own. No libkrun C API call turns the lookup off, and changing `krun_set_kernel` is too late because the lookup runs in `krun_create_ctx`. `PROMPT.md` allows a libkrun patch when a required behavior cannot be reached through the C API.

## Decision

Apply [`patches/libkrun/0001-disable-implicit-libkrunfw-lookup.patch`](../../patches/libkrun/0001-disable-implicit-libkrunfw-lookup.patch) to the pinned tag. It replaces the `KRUNFW` initializer with `LazyLock::new(|| None)`.

- The public C API and ABI do not change.
- External-kernel boot through `krun_set_kernel` works as before. `krun_start_enter` already skips libkrunfw when an external kernel is set.
- A context without a kernel fails in `krun_start_enter` with the existing `Couldn't find or load libkrunfw` message and `-ENOENT`.
- libkrun cannot use libkrunfw with this patch. If sbxr later ships libkrunfw, replace this patch with one that takes an absolute path or an already opened handle, and record that in a new decision.

`scripts/libkrun/check.sh` tests the built library: with a same-name canary libkrunfw in the current directory, next to libkrun, and in the loader search paths, `krun_create_ctx`, external-kernel configuration, and a firmware boot attempt never run the canary's constructor. A control run proves that a bare-name `dlopen` in the same setup does load the canary.

## Upstream issue

The user chose not to file an upstream libkrun issue for this patch. The patch header links to this record instead of an issue. Related upstream changes, for context: [libkrun#256](https://github.com/libkrun/libkrun/pull/256) added optional dynamic firmware loading, and [libkrun#283](https://github.com/libkrun/libkrun/pull/283) made a missing libkrunfw a non-fatal `None`.

## Reproducibility

The branch CI run and the tag run produced different tarball hashes, so libkrun artifacts are not byte-reproducible across runs. Published tags are immutable and attested. `mise.toml` pins the released artifact hashes.

For a new patched build, set `LIBKRUN_REVISION` in `mise.toml` before creating the annotated `libkrun-v<LIBKRUN_VERSION>-<LIBKRUN_REVISION>` tag. After publication, copy the three `LIBKRUN_SHA256_*` values from the release job into `mise.toml`.

## Rejected options

- Preload libkrunfw by absolute path: sbxr does not ship libkrunfw, and the bare-name lookup still runs when the preload is absent.
- Run `sbxr __vm` from a trusted current directory with a clean environment: this does not cover the default system library directories and depends on every caller getting it right.
- Defer the lookup from `krun_create_ctx` to `krun_start_enter`: a firmware boot would still search by bare name.
