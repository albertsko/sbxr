package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	libkrunFilename       = "libkrun.1.dylib"
	hypervisorEntitlement = "com.apple.security.hypervisor"
	virtualizationCaveat  = "these are access prerequisites, not proof that a VM boots"
)

func platformChecks(ctx context.Context) []doctorCheck {
	return []doctorCheck{virtualizationCheck(
		func() (uint32, error) { return unix.SysctlUint32("kern.hv_support") },
		func() ([]byte, error) { return signedEntitlements(ctx) },
	)}
}

func virtualizationCheck(hvSupport func() (uint32, error), entitlements func() ([]byte, error)) doctorCheck {
	var failures []string

	hint := ""

	support, err := hvSupport()

	switch {
	case err != nil:
		failures = append(failures, "read kern.hv_support: "+err.Error())
	case support != 1:
		failures = append(
			failures,
			fmt.Sprintf("kern.hv_support is %d; this Mac does not offer Hypervisor.framework", support),
		)
	}

	plist, err := entitlements()
	if err == nil {
		err = requireEntitlement(plist, hypervisorEntitlement)
	}

	if err != nil {
		failures = append(failures, "hypervisor entitlement: "+err.Error())
		hint = "Install a signed sbxr release, or build with mise run build to sign with " + hypervisorEntitlement
	}

	if len(failures) != 0 {
		return newCheck(checkVirtualization, checkError, strings.Join(failures, "; "),
			hint)
	}

	return newCheck(checkVirtualization, checkOK,
		"kern.hv_support is 1 and the executable has "+hypervisorEntitlement+"; "+virtualizationCaveat, "")
}

// signedEntitlements reads the running executable's entitlements through a bounded codesign call.
func signedEntitlements(ctx context.Context) ([]byte, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate executable: %w", err)
	}

	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return nil, fmt.Errorf("resolve executable: %w", err)
	}

	var stderr bytes.Buffer

	command := exec.CommandContext(ctx, "/usr/bin/codesign", "-d", "--entitlements", "-", "--xml", executable)
	command.Stderr = &stderr

	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("codesign: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}

	return output, nil
}

// requireEntitlement accepts a plist only when key is followed directly by <true/>.
func requireEntitlement(plist []byte, key string) error {
	decoder := xml.NewDecoder(bytes.NewReader(plist))
	decoder.Strict = false

	matched := false
	depth := 0

	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%s is missing", key)
		}

		if err != nil {
			return fmt.Errorf("parse entitlements: %w", err)
		}

		if _, ok := token.(xml.EndElement); ok {
			depth--
			continue
		}

		element, ok := token.(xml.StartElement)
		if !ok {
			continue
		}

		depth++
		if depth != 3 {
			continue
		}

		if matched {
			if element.Name.Local == "true" {
				return nil
			}

			return fmt.Errorf("%s is not true", key)
		}

		if element.Name.Local == "key" {
			var name string
			if err := decoder.DecodeElement(&name, &element); err != nil {
				return fmt.Errorf("parse entitlements: %w", err)
			}

			matched = name == key
			depth--
		}
	}
}
