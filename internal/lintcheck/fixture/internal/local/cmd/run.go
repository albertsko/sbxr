// Package cmd is a lint fixture. Only the top-level cmd/ may call os.Exit.
package cmd

import "os"

// Run calls os.Exit outside an allowed path.
func Run() {
	os.Exit(1) // want: forbidigo:os.Exit
}
