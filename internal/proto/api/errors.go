package api

// ErrorCode is a stable machine-readable error category.
type ErrorCode string

const (
	ErrorCodeUsage             ErrorCode = "usage"
	ErrorCodeDaemonUnreachable ErrorCode = "daemon_unreachable"
	ErrorCodeNotFound          ErrorCode = "not_found"
	ErrorCodeConflict          ErrorCode = "conflict"
	ErrorCodePolicyDenied      ErrorCode = "policy_denied"
	ErrorCodeConfigInvalid     ErrorCode = "config_invalid"
	ErrorCodeAssertionFailure  ErrorCode = "assertion_failure"
	ErrorCodeWakeFailed        ErrorCode = "wake_failed"
	ErrorCodeWakeTimeout       ErrorCode = "wake_timeout"
)

// String returns the wire value of c.
func (c ErrorCode) String() string {
	return string(c)
}

// ExitCode is a documented sbxr process exit code.
type ExitCode int

const (
	ExitCodeOK                ExitCode = 0
	ExitCodeUsage             ExitCode = 64
	ExitCodeConfigInvalid     ExitCode = 65
	ExitCodeNotFound          ExitCode = 66
	ExitCodeDaemonUnreachable ExitCode = 69
	ExitCodeAssertionFailure  ExitCode = 70
	ExitCodeConflict          ExitCode = 73
	ExitCodePolicyDenied      ExitCode = 77
)
