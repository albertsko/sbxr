package main

import (
	"errors"
	"strings"
	"testing"
)

const signedPlist = `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" ` +
	`"https://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict>` +
	`<key>com.apple.security.hypervisor</key><true/></dict></plist>`

func TestDarwinVirtualizationCheck(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, plist, state, detail string
		support                    uint32
		sysctlErr, codesignErr     error
	}{
		{
			name: "nested only", support: 1, state: checkError, detail: "is missing",
			plist: `<plist><dict><key>nested</key><dict>` +
				`<key>com.apple.security.hypervisor</key><true/></dict></dict></plist>`,
		},
		{name: "ready", plist: signedPlist, support: 1, state: checkOK, detail: "not proof that a VM boots"},
		{name: "unsupported", plist: signedPlist, support: 0, state: checkError, detail: "kern.hv_support is 0"},
		{name: "sysctl", plist: signedPlist, sysctlErr: errors.New("ENOENT"), state: checkError, detail: "ENOENT"},
		{
			name: "unsigned", support: 1, codesignErr: errors.New("code object is not signed"), state: checkError,
			detail: "not signed",
		},
		{
			name: "no entitlement", plist: `<plist><dict></dict></plist>`, support: 1, state: checkError,
			detail: "is missing",
		},
		{
			name: "false entitlement", support: 1, state: checkError, detail: "is not true",
			plist: `<plist><dict><key>com.apple.security.hypervisor</key><false/></dict></plist>`,
		},
		{
			name: "other key true", support: 1, state: checkError, detail: "is not true",
			plist: `<plist><dict><key>com.apple.security.hypervisor</key><false/>` +
				`<key>com.apple.security.app-sandbox</key><true/></dict></plist>`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			check := virtualizationCheck(
				func() (uint32, error) { return test.support, test.sysctlErr },
				func() ([]byte, error) { return []byte(test.plist), test.codesignErr },
			)
			if (test.name == "unsupported" || test.name == "sysctl") && check.Hint != "" {
				t.Fatalf("hardware failure has signing hint: %+v", check)
			}

			if check.Name != checkVirtualization || check.State != test.state ||
				!strings.Contains(check.Detail, test.detail) {
				t.Fatalf("check = %+v, want %s containing %q", check, test.state, test.detail)
			}
		})
	}
}
