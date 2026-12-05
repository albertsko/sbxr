// Command other is a lint fixture.
package main

import (
	"github.com/albertsko/sbxr/internal/build/imagecache" // want: depguard:build-consumers
	"github.com/albertsko/sbxr/internal/build/initramfs"  // want: depguard:build-consumers
	"github.com/albertsko/sbxr/internal/build/kernel"     // want: depguard:build-consumers
	"github.com/albertsko/sbxr/internal/build/release"    // want: depguard:build-consumers
	"github.com/albertsko/sbxr/internal/build/rootfs"     // want: depguard:build-consumers
)

func main() {
	println(kernel.X)
	println(initramfs.X, rootfs.X, imagecache.X)
	println(release.X)
}
