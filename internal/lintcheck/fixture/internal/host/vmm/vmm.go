// Package vmm is a lint fixture.
package vmm

import (
	"github.com/albertsko/sbxr/internal/local/paths" // want: depguard:reusable
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// X is a fixture symbol.
const X = paths.X + guestapi.X
