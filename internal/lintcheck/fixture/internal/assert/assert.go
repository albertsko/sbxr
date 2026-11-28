// Package assert is a lint fixture.
package assert

import (
	"os"

	"github.com/albertsko/sbxr/internal/local" // want: depguard:assert
)

// Fail may call os.Exit, but not recover.
func Fail() {
	defer func() {
		_ = recover() // want: forbidigo:recover
	}()

	_ = local.X

	os.Exit(70)
}
