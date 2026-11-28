// Package logging is a lint fixture.
package logging

import (
	"log/slog"

	"github.com/albertsko/sbxr/internal/assert" // want: depguard:logging
)

// X is a fixture symbol.
const X = 1

// Use keeps the imports used.
func Use(logger *slog.Logger) {
	assert.Fail()
	logger.Info("static message")
}
