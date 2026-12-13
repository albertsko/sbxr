// Command sbxr-release stages and verifies accepted host archives.
package main

import (
	"fmt"
	"os"

	"github.com/albertsko/sbxr/internal/release"
)

func main() {
	if err := release.Run(os.Args[1:], os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
