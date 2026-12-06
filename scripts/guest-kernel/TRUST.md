# Kernel input authentication

[`stage.sh`](stage.sh) accepts only Linux 6.18.y and checks the compressed source against the SHA-256
in [`source-pin.sh`](source-pin.sh) before extraction. It fetches no seed config.
Normal builds use this reviewed hash. For a source bump, `--verify-signature` also verifies the detached
signature on the decompressed tar before extraction. The only keyring is [`stable.gpg`](stable.gpg).
A successful signature must identify the primary fingerprint hardcoded in the verifier.
Ambient `KERNEL_SIGNER` and other historical consumer pins cannot change that trust anchor.

`stable.gpg` contains the minimal public key for Greg Kroah-Hartman. Verify the full primary fingerprint against the [kernel.org release signing guide](https://www.kernel.org/signature.html) before replacing the keyring. Inspect the public key in an empty temporary GnuPG home. Do not fetch a key by short ID or trust the issuer field of a downloaded signature as the authority for a key change.

The reviewed primary fingerprint is `647F28654894E3BD457199BE38DBBDC86092693E`.
Record the signature result and fingerprint in the bump PR. Do not fetch keys by ID.
Negative verification must identify a checksum or signer-fingerprint mismatch and leave no extracted source tree.
Test a different fingerprint by mutating a scratch copy of the verifier, not by overriding the environment.

The standalone producer is retired. Historical published assets remain available, but consumer pins are retired.
Historical source retrieval is documented in [README.md](README.md).
Candidates use maintained defconfigs and distro LLVM, with no reproducibility epoch or byte-repeatability promise.
The release train may reuse validated kernel outputs keyed to their complete native producer inputs.
It never reuses a release root. Sources and notices are published before guests.
See [release source retrieval](../../docs/guest-delivery.md#sources-and-package-alerts).

## amd64 direct-loader contract

[libkrun 1.19.8](https://github.com/containers/libkrun/blob/v1.19.8/src/vmm/src/builder.rs#L1191-L1200) uses the ELF `e_entry` as the guest physical entry, not the PVH note. [linux-loader 0.13.2](https://github.com/rust-vmm/linux-loader/blob/c71d161ffae639ddd96d06418ee678bf4b73b57e/src/loader/elf/mod.rs#L218-L295) copies each nonempty `PT_LOAD` from `p_offset` to `p_paddr` without using `p_flags` for guest page permissions. sbxr additionally requires the entry to resolve to executable, file-backed bytes. Linux [places `startup_64` in init text](https://github.com/gregkh/linux/blob/v6.18.65/arch/x86/kernel/head_64.S#L31-L39). Its [linker script](https://github.com/gregkh/linux/blob/v6.18.65/arch/x86/kernel/vmlinux.lds.S#L195-L215) places the executable `.init.text` section under the RW data program header. For this layout sbxr checks section type, allocation and execute flags, absence of the write flag, file bounds, and correspondence between section and segment virtual and file addresses. Ordinary writable data and uninitialized bytes are not valid entry points.
