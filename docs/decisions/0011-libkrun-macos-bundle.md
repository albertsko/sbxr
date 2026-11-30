# 0011: Ship libkrun as a Mach-O bundle on macOS

Build libkrun for Darwin arm64 as `MH_BUNDLE`. Keep the payload name `libkrun.1.dylib`: sbxr opens the file at an absolute path with `purego.Dlopen`, not through a link-time install name. Linux keeps its shared library and SONAME.

The signed macOS payload must survive both archive extraction and Homebrew source installation byte-for-byte. Homebrew changed the previous dylib's `@loader_path` ID to the formula's absolute `opt` path and replaced its signature.

## Why a bundle stays unchanged

- Homebrew [walks the keg](https://github.com/Homebrew/brew/blob/782d23ae5e843eb35fe5052a48c875b42481e92a/Library/Homebrew/extend/os/mac/keg_relocate.rb#L228-L246) for Mach-O executables, dylibs and bundles. It skips directories, symlinks and repeated hardlinks. A `.dylib` suffix does not opt a bundle out of inspection.
- [`fix_dynamic_linkage`](https://github.com/Homebrew/brew/blob/782d23ae5e843eb35fe5052a48c875b42481e92a/Library/Homebrew/extend/os/mac/keg_relocate.rb#L79-L132) rewrites the install ID only for dylibs. It repairs dependency install names, relocates rpaths and removes duplicate or build-directory rpaths. It writes and re-signs only files it modified.
- The [dependency and ID rules](https://github.com/Homebrew/brew/blob/782d23ae5e843eb35fe5052a48c875b42481e92a/Library/Homebrew/extend/os/mac/keg_relocate.rb#L135-L197) skip variable references in the unresolved linkage pass and normally place a dylib ID under `opt`. Absolute system dependencies are neither rooted in the build directory nor under the Homebrew prefix. With no `LC_ID_DYLIB` or `LC_RPATH`, the bundle has nothing for Homebrew to change.

Build the static library from the same pinned source, patches and Makefile feature flags. Link it with `clang -bundle`, export the `krun_*` API, and sign the result ad hoc before packaging. The build checks the export list, dependency closure, signature, deployment target and firmware-lookup canary. The hosted Homebrew install and upgrade compare both the bytes and the libkrun CDHash against each input archive.

## Rejected alternatives

- **Absolute `opt` ID:** ties the signed artifact to one Homebrew prefix. The same download must also work without Homebrew.
- **Restore archive bytes in `post_install`:** overwrites the result of the installation under test and makes the formula responsible for repairing a signature.
- **Accept re-signing:** the installed code would no longer be the pinned artifact. A valid replacement signature does not prove byte identity.
