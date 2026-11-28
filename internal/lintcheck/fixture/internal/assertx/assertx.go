// Package assertx is a lint fixture. Its path only starts like internal/assert.
package assertx

import "os"

// Fail calls os.Exit outside an allowed path.
func Fail() {
	os.Exit(1) // want: forbidigo:os.Exit
}
