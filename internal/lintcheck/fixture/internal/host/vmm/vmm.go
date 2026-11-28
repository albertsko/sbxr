// Package vmm is a lint fixture.
package vmm

import (
	"github.com/albertsko/sbxr/internal/guest/dockerproxy" // want: depguard:reusable
	"github.com/albertsko/sbxr/internal/local/config"      // want: depguard:reusable
	"github.com/albertsko/sbxr/internal/proto/api"
)

// X is a fixture symbol.
const X = dockerproxy.X + config.X + api.X
