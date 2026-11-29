package creds

import (
	"context"
	"time"
)

const (
	codeMissing          = "missing"
	codeLocked           = "locked"
	codeApprovalRequired = "approval_required"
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
//nolint:errname // The frozen Stage 4 API names this static failure type Failure.
type Failure struct {
	Code string
}

// Error returns a static description of the failure code.
func (e *Failure) Error() string {
	switch e.Code {
	case codeMissing:
		return "credential source is missing"
	case codeLocked:
		return "credential source is locked"
	case codeApprovalRequired:
		return "credential source requires approval"
	case codeUnavailable:
		return "credential source is unavailable"
	case codeTimeout:
		return "credential resolution timed out"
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
