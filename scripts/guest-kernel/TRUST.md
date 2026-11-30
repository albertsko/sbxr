# Kernel input authentication

`stage.sh` checks the compressed source and both seed files against the `mise.toml` SHA-256 pins. Before extracting anything, it decompresses the tar stream and verifies its detached signature with `gpgv`. The only keyring is `stable.gpg`. A successful signature must identify the pinned primary fingerprint.

`stable.gpg` contains the minimal public key for Greg Kroah-Hartman. Verify the full primary fingerprint against the [kernel.org release signing guide](https://www.kernel.org/signature.html) before replacing the keyring. Inspect the public key in an empty temporary GnuPG home. Do not fetch a key by short ID or trust the issuer field of a downloaded signature as the authority for a key change.

The initial release uses fingerprint `647F28654894E3BD457199BE38DBBDC86092693E`. Its source epoch is the `released.timestamp` value for `6.18.65` in the [kernel.org release feed](https://www.kernel.org/releases.json). Neither the signing time nor the date of the Ubuntu snapshot sets the kernel epoch.

The seeds are the unmodified `config-libkrunfw_aarch64` and `config-libkrunfw_x86_64` files in [smol-machines/libkrunfw at the pinned commit](https://github.com/smol-machines/libkrunfw/tree/216959180aca9b7c56125d48a121ae91f0b77d03). Their version comments are not the kernel version.
