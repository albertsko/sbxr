// Command sbxr-tap renders a Homebrew formula to stdout without publishing it.
package main

import (
	"fmt"
	"os"

	"github.com/albertsko/sbxr/packaging/homebrew"
)

func main() {
	if err := homebrew.Render(os.Stdout, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
