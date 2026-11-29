//go:build !darwin

package cli

func checkKeychainHelper(string) DoctorCheck {
	return DoctorCheck{
		Name:        "keychain_helper",
		Status:      CheckSkipped,
		Detail:      "the keychain helper is required only on macOS",
		Remediation: "",
	}
}
