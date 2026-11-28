// Package assert checks invariants that sbxr's own code guarantees.
//
// A failed assertion writes the message, the details, and the stack to
// stderr and to the crash file, then exits with [ExitCode]. It never panics,
// so a recover, such as the one in net/http, cannot hide it. Return errors
// for anything that crosses a boundary instead: user input, files, network,
// the guest, FFI, and time.
//
// Details are key/value pairs, as in log/slog. Values that implement
// [slog.LogValuer], such as logging.Secret, are resolved, so secrets stay
// redacted.
package assert

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"sync"
	"time"
)

// ExitCode is the exit status after a failed assertion (EX_SOFTWARE).
const ExitCode = 70

const (
	keyGot  = "got"
	keyWant = "want"
)

// message is unexported, so callers can pass only untyped string constants.
// This keeps assertion messages static.
type message string

var (
	mu    sync.Mutex
	crash io.Writer
)

// SetCrashFile makes failed assertions also write to w. cmd/ calls it once
// at startup with the file it passes to [debug.SetCrashOutput].
func SetCrashFile(w io.Writer) {
	mu.Lock()
	defer mu.Unlock()

	crash = w
}

// That fails when cond is false.
func That(cond bool, msg message, details ...any) {
	if cond {
		return
	}

	fail(msg, details)
}

// Equal fails when got and want differ. It adds both to the details.
func Equal[T comparable](got, want T, msg message, details ...any) {
	if got == want {
		return
	}

	fail(msg, append([]any{keyGot, got, keyWant, want}, details...))
}

// Unreachable always fails. Use it for code paths that must never run.
func Unreachable(msg message, details ...any) {
	fail(msg, details)
}

func fail(msg message, details []any) {
	report := format(msg, details)

	// Hold the lock until exit, so a second failure cannot interleave output.
	mu.Lock()

	// The process exits next, so a failed diagnostic write changes nothing.
	_, _ = os.Stderr.Write(report)

	if crash != nil {
		_, _ = crash.Write(report)

		if f, ok := crash.(interface{ Sync() error }); ok {
			_ = f.Sync()
		}
	}

	os.Exit(ExitCode)
}

func format(msg message, details []any) []byte {
	var buf bytes.Buffer

	buf.WriteString("assertion failed: ")

	handler := slog.NewTextHandler(&buf, &slog.HandlerOptions{
		AddSource:   false,
		Level:       nil,
		ReplaceAttr: dropLevel,
	})
	// A zero time makes the handler omit the time.
	record := slog.NewRecord(time.Time{}, slog.LevelError, string(msg), 0)
	record.Add(details...)

	// A text handler that writes to a bytes.Buffer cannot fail.
	_ = handler.Handle(context.Background(), record)

	buf.Write(debug.Stack())

	return buf.Bytes()
}

func dropLevel(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.LevelKey {
		return slog.Attr{}
	}

	return a
}
