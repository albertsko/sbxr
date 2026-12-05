# Kernel input authentication

`stage.sh` checks the compressed source and both seed files against the `mise.toml` SHA-256 pins. Before extracting anything, it decompresses the tar stream and verifies its detached signature with `gpgv`. The only keyring is `stable.gpg`. A successful signature must identify the pinned primary fingerprint.

`stable.gpg` contains the minimal public key for Greg Kroah-Hartman. Verify the full primary fingerprint against the [kernel.org release signing guide](https://www.kernel.org/signature.html) before replacing the keyring. Inspect the public key in an empty temporary GnuPG home. Do not fetch a key by short ID or trust the issuer field of a downloaded signature as the authority for a key change.

The initial release uses fingerprint `647F28654894E3BD457199BE38DBBDC86092693E`. Its source epoch is the `released.timestamp` value for `6.18.65` in the [kernel.org release feed](https://www.kernel.org/releases.json). Neither the signing time nor Ubuntu package selection sets the kernel epoch.

The OCI producer is retired. Published assets and their admitted consumer pins remain valid.
The current workflow only checks kernel assertions. Historical source retrieval is documented in [README.md](README.md).

The seeds are the unmodified `config-libkrunfw_aarch64` and `config-libkrunfw_x86_64` files in [smol-machines/libkrunfw at the pinned commit](https://github.com/smol-machines/libkrunfw/tree/216959180aca9b7c56125d48a121ae91f0b77d03). Their version comments are not the kernel version.

## amd64 direct-loader contract

[libkrun 1.19.8](https://github.com/containers/libkrun/blob/v1.19.8/src/vmm/src/builder.rs#L1191-L1200) uses the ELF `e_entry` as the guest physical entry, not the PVH note. [linux-loader 0.13.2](https://github.com/rust-vmm/linux-loader/blob/c71d161ffae639ddd96d06418ee678bf4b73b57e/src/loader/elf/mod.rs#L218-L295) copies each nonempty `PT_LOAD` from `p_offset` to `p_paddr` without using `p_flags` for guest page permissions. sbxr additionally requires the entry to resolve to executable, file-backed bytes. Linux [places `startup_64` in init text](https://github.com/gregkh/linux/blob/v6.18.65/arch/x86/kernel/head_64.S#L31-L39). Its [linker script](https://github.com/gregkh/linux/blob/v6.18.65/arch/x86/kernel/vmlinux.lds.S#L195-L215) places the executable `.init.text` section under the RW data program header. For this layout sbxr checks section type, allocation and execute flags, absence of the write flag, file bounds, and correspondence between section and segment virtual and file addresses. Ordinary writable data and uninitialized bytes are not valid entry points.
