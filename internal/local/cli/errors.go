// Package cli implements the local sbxr command-line client.
package cli

import (
	"errors"

	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/proto/api"
)

// Error is a local CLI failure with a stable machine-readable category.
type Error struct {
	code    api.ErrorCode
	message string
	err     error
}

// NewError returns a CLI error with code and message.
func NewError(code api.ErrorCode, message string) *Error {
	return &Error{code: code, message: message, err: nil}
}

// WrapError returns a CLI error that adds message and retains err.
func WrapError(code api.ErrorCode, message string, err error) *Error {
	return &Error{code: code, message: message, err: err}
}

// Error returns the human-readable error message.
func (e *Error) Error() string {
	switch {
	case e.message == "" && e.err != nil:
		return e.err.Error()
	case e.err == nil:
		return e.message
	default:
		return e.message + ": " + e.err.Error()
	}
}

// Unwrap returns the underlying failure.
func (e *Error) Unwrap() error {
	return e.err
}

// Is reports whether target has the same stable error category.
func (e *Error) Is(target error) bool {
	other, ok := target.(*Error)
	return ok && e.code == other.code
}

// Code returns the stable error code for err.
func Code(err error) api.ErrorCode {
	if err == nil {
		return ""
	}

	if localError, ok := errors.AsType[*Error](err); ok {
		return localError.code
	}

	if rpcError, ok := errors.AsType[*jsonrpc.Error](err); ok && rpcError.Data.Code != "" {
		return rpcError.Data.Code
	}

	return api.ErrorCodeAssertionFailure
}

// ExitCode returns the documented process exit code for err.
func ExitCode(err error) api.ExitCode {
	switch Code(err) {
	case "":
		return api.ExitCodeOK
	case api.ErrorCodeUsage:
		return api.ExitCodeUsage
	case api.ErrorCodeConfigInvalid:
		return api.ExitCodeConfigInvalid
	case api.ErrorCodeNotFound:
		return api.ExitCodeNotFound
	case api.ErrorCodeDaemonUnreachable, api.ErrorCodeWakeFailed, api.ErrorCodeWakeTimeout:
		return api.ExitCodeDaemonUnreachable
	case api.ErrorCodeAssertionFailure:
		return api.ExitCodeAssertionFailure
	case api.ErrorCodeConflict:
		return api.ExitCodeConflict
	case api.ErrorCodePolicyDenied:
		return api.ExitCodePolicyDenied
	default:
		return api.ExitCodeAssertionFailure
	}
}
