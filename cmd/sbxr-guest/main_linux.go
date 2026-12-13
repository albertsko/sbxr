// Command sbxr-guest runs as /init in the Linux initramfs.
package main

import (
	"log"
	"os"

	"github.com/albertsko/sbxr/internal/guest"
)

func main() {
	logger := log.New(os.Stderr, "sbxr-guest: ", 0)
	logger.Fatal(guest.Run(logger))
}
