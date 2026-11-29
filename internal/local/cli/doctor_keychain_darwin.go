//go:build darwin

package cli

import (
	"strconv"

	"github.com/albertsko/sbxr/internal/platform/darwin/secretstore"
)

func checkKeychainHelper(goos string) DoctorCheck {
	const name = "keychain_helper"

	if goos != "darwin" {
		return DoctorCheck{
			Name:        name,
			Status:      CheckSkipped,
			Detail:      "the keychain helper is required only on macOS",
			Remediation: "",
		}
	}

	info, err := secretstore.InspectInstalledHelper()
	if err != nil {
		return DoctorCheck{
			Name:        name,
			Status:      CheckFail,
			Detail:      err.Error(),
			Remediation: "reinstall a verified supported package",
		}
	}

	return DoctorCheck{
		Name:   name,
		Status: CheckPass,
		Detail: "version " + info.Version + ", protocol " +
			strconv.Itoa(info.Protocol) + ", sha256 " + info.Digest + ", path " + info.Path,
		Remediation: "",
	}
}
