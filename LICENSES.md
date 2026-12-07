# Licenses and source offer

sbxr is distributed under the MIT license. See [LICENSE.md](LICENSE.md).

The host distribution includes the Linux kernel (`linux`), `crun`, `mke2fs` from e2fsprogs,
and `argp-standalone`. These components and packages in the default Ubuntu + Docker image
include software under the GPL, LGPL, and other licenses. Copyright and license notices
for image packages remain in `/usr/share/doc/*/copyright`.

## Written offer for corresponding source

For at least three years after distribution of each binary or image, the sbxr distributor
offers any third party a complete machine-readable copy of the corresponding source for
the GPL and LGPL software distributed with it, including `linux`, `crun`, `mke2fs`,
`argp-standalone`, and image packages. This includes the patches, build scripts, and other
materials required by the applicable licenses. The charge will not exceed the cost of
physically distributing the source. Request source through the
[sbxr issue tracker](https://github.com/albertsko/sbxr/issues), identifying the release or
image digest and the requested components. Release source assets are also available on
the [releases page](https://github.com/albertsko/sbxr/releases).

The image records installed package names, versions, and source package names in
`/usr/share/sbxr/packages.tsv`. Docker packages correspond to the upstream tags for the
versions recorded there, or to the exact upstream commit reported by the binary when no
matching tag exists. Ubuntu package sources and Docker upstream sources are included in
this offer. The image carries a copy of this notice at `/usr/share/sbxr/LICENSES.md`.
