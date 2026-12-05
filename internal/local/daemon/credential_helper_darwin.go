//go:build darwin

package daemon

import (
	"errors"

	"github.com/albertsko/sbxr/internal/host/creds"
	"github.com/albertsko/sbxr/internal/platform/darwin/secretstore"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const keychainEnrollmentNotice = "This source reads an existing generic-password item. " +
	"The item must already allow the installed sbxr keychain helper. " +
	"sbxr will not open an approval dialog or change the item's access rules. " +
	"If access is denied, manage a narrow grant outside sbxr or choose a file source."

func keychainVerification() *api.CredentialVerification {
	info, err := secretstore.InspectInstalledHelper()
	helper := keychainHelper(info)

	if err != nil {
		reason := "helper_integrity"

		message := err.Error()
		if failure, ok := errors.AsType[*secretstore.Failure](err); ok {
			mapped := &creds.Failure{Code: failure.Code}
			reason = mapped.Code
			message = mapped.Error()
		}

		return &api.CredentialVerification{
			Verified: false,
			Reason:   reason,
			Message:  message,
			Notice:   keychainEnrollmentNotice,
			Helper:   helper,
		}
	}

	return &api.CredentialVerification{
		Verified: false,
		Reason:   "",
		Message:  "",
		Notice:   keychainEnrollmentNotice,
		Helper:   helper,
	}
}

func keychainHelper(info secretstore.HelperInfo) *api.KeychainHelper {
	if info.Path == "" {
		return nil
	}

	return &api.KeychainHelper{
		Path:     info.Path,
		Version:  info.Version,
		Digest:   info.Digest,
		Protocol: info.Protocol,
	}
}
