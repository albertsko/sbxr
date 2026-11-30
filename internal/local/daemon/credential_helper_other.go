//go:build !darwin

package daemon

import "github.com/albertsko/sbxr/internal/proto/api"

func keychainVerification() *api.CredentialVerification {
	return &api.CredentialVerification{
		Verified: false,
		Reason:   "",
		Message:  "",
		Notice:   "",
		Helper:   nil,
	}
}
