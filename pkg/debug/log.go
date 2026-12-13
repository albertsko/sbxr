// Package debug provides structured diagnostics for sbxr processes.
package debug

import (
	"io"
	"log/slog"
	"strings"
)

// Logger accepts only diagnostic fields. Keep provider output and untrusted
// request bodies out of messages, which are not structured attributes.
func Logger(w io.Writer) *slog.Logger {
	var options slog.HandlerOptions

	options.ReplaceAttr = func(_ []string, a slog.Attr) slog.Attr {
		switch strings.ToLower(a.Key) {
		case "authorization", "cookie", "token", "secret", "password", "env", "private_key":
			return slog.String(a.Key, "[redacted]")
		default:
			return a
		}
	}

	return slog.New(slog.NewJSONHandler(w, &options))
}
