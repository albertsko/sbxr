// Package config is a lint fixture for sloglint settings.
package config

import (
	"fmt"
	"log/slog"
)

// X is a fixture symbol.
const X = 1

const (
	keyHost  = "host"
	keyCamel = "hostName"
)

// Log covers the sloglint settings.
func Log(logger *slog.Logger, name string) {
	logger.Info("static message", keyHost, name)
	slog.Info("global logger")                // want: sloglint
	logger.Info(fmt.Sprintf("host %s", name)) // want: sloglint
	logger.Info("raw key", "host", name)      // want: sloglint
	logger.Info("camel key", keyCamel, name)  // want: sloglint
}
