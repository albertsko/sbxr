// Package api is a lint fixture.
package guestapi

import (
	"net/http"

	"github.com/albertsko/sbxr/internal/local" // want: depguard:proto
	cfg "github.com/knadh/koanf/v2"            // want: depguard:proto depguard:config
)

// X is a fixture symbol.
const X = cfg.X + local.X + http.StatusOK
