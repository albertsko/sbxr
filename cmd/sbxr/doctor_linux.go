package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	libkrunFilename    = "libkrun.so.1"
	kvmGetAPIVersion   = 0xae00 // KVM_GET_API_VERSION, _IO(KVMIO, 0x00).
	kvmStableAPI       = 12
	virtualizationNote = "this is an access prerequisite, not proof that a VM boots"
)

func platformChecks(ctx context.Context) []doctorCheck {
	return []doctorCheck{
		kvmCheck("/dev/kvm"),
		lingerCheck(func() (string, error) { return readLinger(ctx) }),
	}
}

func kvmCheck(path string) doctorCheck {
	const hint = "Enable KVM and add your user to the group that owns /dev/kvm"

	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return newCheck(checkVirtualization, checkError, fmt.Sprintf("open %s read-write: %v", path, err), hint)
	}
	defer func() { _ = unix.Close(fd) }()

	version, err := unix.IoctlRetInt(fd, kvmGetAPIVersion)
	if err != nil {
		return newCheck(checkVirtualization, checkError, fmt.Sprintf("KVM_GET_API_VERSION on %s: %v", path, err), hint)
	}

	if version != kvmStableAPI {
		detail := fmt.Sprintf("KVM API version %d, want %d", version, kvmStableAPI)
		return newCheck(checkVirtualization, checkError, detail, hint)
	}

	return newCheck(checkVirtualization, checkOK,
		fmt.Sprintf("%s opens read-write and reports KVM API %d; %s", path, version, virtualizationNote), "")
}

func readLinger(ctx context.Context) (string, error) {
	var stderr bytes.Buffer

	uid := strconv.Itoa(os.Getuid())
	command := exec.CommandContext(ctx, "loginctl", "show-user", uid, "--property=Linger", "--value")
	command.Stderr = &stderr

	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("loginctl show-user: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}

	return strings.TrimSpace(string(output)), nil
}

func lingerCheck(read func() (string, error)) doctorCheck {
	const hint = "Run loginctl enable-linger to keep VMs running after logout"

	linger, err := read()

	switch {
	case err != nil:
		return newCheck("linger", checkWarning, "read linger status: "+err.Error(), hint)
	case linger == "yes":
		return newCheck("linger", checkOK, "linger is on: the user manager and VMs stay alive after logout", "")
	case linger == "no":
		return newCheck("linger", checkWarning, "linger is off: VMs stop when your last session ends", hint)
	default:
		return newCheck("linger", checkWarning, fmt.Sprintf("unexpected linger status %q", linger), hint)
	}
}
