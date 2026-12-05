package creds

import (
	"context"
	"time"
)

const (
	codeMissing          = "missing"
	codeLocked           = "locked"
	codeApprovalRequired = "approval_required"
	codeHelperIntegrity  = "helper_integrity"
	codeProtocolMismatch = "protocol_mismatch"
	codeLaunchFailure    = "launch_failure"
	codeUnavailable      = "unavailable"
	codeTimeout          = "timeout"
	codeUnsafeFile       = "unsafe_file"
	codeInvalidValue     = "invalid_value"
	codeCommandFailed    = "command_failed"
	codeStaleGeneration  = "stale_generation"
	codeClosed           = "closed"
)

// Source resolves one credential value on the physical host.
type Source interface {
	Resolve(ctx context.Context) ([]byte, error)
}

// Rule is one immutable credential injection rule.
type Rule struct {
	Name     string
	Domain   string
	Header   string
	Template string
	Revision string
	TTL      time.Duration
	Source   Source
}

// Options configures one host VM's credential manager.
type Options struct {
	HostID         string
	MaxConcurrent  int
	MaxValueBytes  int
	ResolveTimeout time.Duration
}

// Failure reports a credential failure without provider or secret-bearing details.
//
//nolint:errname // The public API names this static failure type Failure.
type Failure struct {
	Code string
}

// Error returns a static description of the failure code.
func (e *Failure) Error() string {
	switch e.Code {
	case codeMissing:
		return "The selected keychain item or credential source is missing."
	case codeLocked:
		return "The selected keychain is locked. Unlock it outside sbxr, then retry."
	case codeApprovalRequired:
		return "The keychain did not authorize the installed sbxr helper. " +
			"Check the item's access policy outside sbxr, or choose a file source. sbxr will not request approval."
	case codeHelperIntegrity:
		return "The installed keychain helper is missing or differs from the expected artifact. " +
			"Reinstall a verified supported package."
	case codeProtocolMismatch:
		return "The installed keychain helper uses an unsupported protocol. Reinstall a verified supported package."
	case codeLaunchFailure:
		return "The installed keychain helper could not be launched. " +
			"Check platform policy and reinstall a verified supported package."
	case codeUnavailable:
		return "The selected keychain or credential source is unavailable."
	case codeTimeout:
		return "The credential operation timed out without requesting approval."
	case codeUnsafeFile:
		return "credential file is unsafe"
	case codeInvalidValue:
		return "credential value is invalid"
	case codeCommandFailed:
		return "credential command failed"
	case codeStaleGeneration:
		return "credential rule generation is stale"
	case codeClosed:
		return "credential manager is closed"
	default:
		return "credential resolution failed"
	}
}

func newFailure(code string) *Failure {
	if !knownFailureCode(code) {
		code = codeUnavailable
	}

	return &Failure{Code: code}
}

func knownFailureCode(code string) bool {
	switch code {
	case codeMissing,
		codeLocked,
		codeApprovalRequired,
		codeHelperIntegrity,
		codeProtocolMismatch,
		codeLaunchFailure,
		codeUnavailable,
		codeTimeout,
		codeUnsafeFile,
		codeInvalidValue,
		codeCommandFailed,
		codeStaleGeneration,
		codeClosed:
		return true
	default:
		return false
	}
}
