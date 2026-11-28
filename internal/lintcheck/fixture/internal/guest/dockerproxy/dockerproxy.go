// Package dockerproxy is a lint fixture.
package dockerproxy

import (
	"github.com/albertsko/sbxr/internal/guest/agent"
	"github.com/albertsko/sbxr/internal/local" // want: depguard:guest
)

// X is a fixture symbol.
const X = agent.X + local.X
