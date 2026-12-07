// Package agent is a lint fixture.
package agent

import (
	"github.com/albertsko/sbxr/internal/host" // want: depguard:guest
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// X is a fixture symbol.
const X = host.X + guestapi.X
