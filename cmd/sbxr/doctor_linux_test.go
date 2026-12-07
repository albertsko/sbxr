package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxVirtualizationCheck(t *testing.T) {
	t.Parallel()

	missing := kvmCheck(filepath.Join(t.TempDir(), "kvm"))
	if missing.State != checkError || !strings.Contains(missing.Detail, "read-write") || missing.Hint == "" {
		t.Fatalf("missing device = %+v", missing)
	}

	// /dev/null opens read-write but rejects KVM ioctls.
	notKVM := kvmCheck(os.DevNull)
	if notKVM.State != checkError || !strings.Contains(notKVM.Detail, "KVM_GET_API_VERSION") {
		t.Fatalf("non-KVM device = %+v", notKVM)
	}

	if _, err := os.Stat("/dev/kvm"); err == nil {
		if check := kvmCheck("/dev/kvm"); check.State == checkOK && !strings.Contains(check.Detail, "API 12") {
			t.Fatalf("KVM device = %+v", check)
		}
	}
}

func TestLinuxLingerCheck(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		output, state, detail string
		err                   error
	}{
		{output: "yes", state: checkOK, detail: "stay alive after logout"},
		{output: "no", state: checkWarning, detail: "VMs stop when your last session ends"},
		{err: errors.New("no session bus"), state: checkWarning, detail: "no session bus"},
		{output: "maybe", state: checkWarning, detail: "unexpected"},
	} {
		check := lingerCheck(func() (string, error) { return test.output, test.err })
		if check.Name != "linger" || check.State != test.state || !strings.Contains(check.Detail, test.detail) {
			t.Fatalf("linger %q = %+v", test.output, check)
		}

		if test.state == checkWarning && !strings.Contains(check.Hint, "loginctl enable-linger") {
			t.Fatalf("linger hint = %q", check.Hint)
		}
	}
}
