// Package logging holds the shared log keys and helpers for log/slog.
//
// Packages take a *slog.Logger from their caller and never use the global
// logger. Only cmd/ chooses the handler.
package logging

import "log/slog"

// Log keys. Use these constants instead of raw strings, so every package
// logs the same fact under the same key.
const (
	KeyComponent = "component"
	KeyDuration  = "duration"
	KeyError     = "error"
	KeyHost      = "host"
	KeyPath      = "path"
	KeyPID       = "pid"
)

// Redacted replaces a [Secret] in every output.
const Redacted = "[REDACTED]"

// Secret is a string that must never reach logs or other output.
// Convert it with string(s) only where the real value is needed.
type Secret string

// LogValue implements [slog.LogValuer].
func (Secret) LogValue() slog.Value {
	return slog.StringValue(Redacted)
}

// String implements [fmt.Stringer], so fmt verbs print the redacted form.
func (Secret) String() string {
	return Redacted
}

// GoString implements [fmt.GoStringer] for the %#v verb.
func (Secret) GoString() string {
	return Redacted
}

// MarshalText implements [encoding.TextMarshaler], so encoders such as
// encoding/json write the redacted form.
func (Secret) MarshalText() ([]byte, error) {
	return []byte(Redacted), nil
}

// ForHost returns a logger that adds the host VM name to every record.
func ForHost[N ~string](logger *slog.Logger, name N) *slog.Logger {
	return logger.With(KeyHost, string(name))
}

// Err returns an attribute for err under [KeyError].
func Err(err error) slog.Attr {
	return slog.Any(KeyError, err)
}
