package secretstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const securityTool = "/usr/bin/security"

func TestStoreRealTemporaryKeychain(t *testing.T) {
	t.Parallel()

	helperPath := buildHelper(t)
	keychainPath, password := createKeychain(t)
	namespace := "dev.sbxr.test." + randomSuffix(t)
	service := namespace + ".ca"
	account := "host-1"

	store, err := openWithHelper(t.Context(), Options{
		Namespace: namespace,
		Timeout:   2 * time.Second,
	}, helperPath, keychainPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})

	value := []byte("temporary key material")
	if err := store.Create(t.Context(), service, account, value); err != nil {
		t.Fatal(err)
	}

	if err := store.Create(t.Context(), service, account, value); failureCode(err) != "exists" {
		t.Fatalf("duplicate Create() code = %q, want exists", failureCode(err))
	}

	got, err := store.Read(t.Context(), service, account)
	if err != nil {
		t.Fatal(err)
	}

	if string(got) != string(value) {
		t.Fatalf("Read() = %q, want %q", got, value)
	}

	if err := store.Check(t.Context(), service, account); err != nil {
		t.Fatal(err)
	}

	approvalAccount := "approval"
	runSecurity(
		t,
		"add-generic-password",
		"-a", approvalAccount,
		"-s", service,
		"-w", "approval-value",
		"-T", securityTool,
		keychainPath,
	)

	if _, err := store.Read(t.Context(), service, approvalAccount); failureCode(err) != "approval_required" {
		t.Fatalf("approval Read() code = %q, want approval_required", failureCode(err))
	}

	if err := store.Delete(t.Context(), service, approvalAccount); failureCode(err) != "approval_required" {
		t.Fatalf("approval Delete() code = %q, want approval_required", failureCode(err))
	}

	if _, err := store.Read(t.Context(), service, "missing"); failureCode(err) != "missing" {
		t.Fatalf("missing Read() code = %q, want missing", failureCode(err))
	}

	lockedAccount := "locked-item"
	runSecurity(
		t,
		"add-generic-password",
		"-a", lockedAccount,
		"-s", service,
		"-w", "locked-value",
		"-T", helperPath,
		keychainPath,
	)
	runSecurity(t, "lock-keychain", keychainPath)

	if _, err := store.Read(t.Context(), service, lockedAccount); failureCode(err) != failureLocked {
		t.Fatalf("locked Read() code = %q, want locked", failureCode(err))
	}

	if err := store.Create(t.Context(), service, "locked-create", value); failureCode(err) != failureLocked {
		t.Fatalf("locked Create() code = %q, want locked", failureCode(err))
	}

	if err := store.Delete(t.Context(), service, lockedAccount); failureCode(err) != failureLocked {
		t.Fatalf("locked Delete() code = %q, want locked", failureCode(err))
	}

	runSecurity(t, "unlock-keychain", "-p", password, keychainPath)

	if err := store.Delete(t.Context(), service, account); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Read(t.Context(), service, account); failureCode(err) != "missing" {
		t.Fatalf("deleted Read() code = %q, want missing", failureCode(err))
	}
}

func TestStoreHardDeadlineKillsStoppedHelper(t *testing.T) {
	t.Parallel()

	helperPath := buildHelper(t)
	wrapperPath := filepath.Join(t.TempDir(), "stopped-helper")

	script := "#!/bin/sh\nkill -STOP $$\nexec " + helperPath + "\n"
	if err := os.WriteFile(wrapperPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	store, err := openWithHelper(t.Context(), Options{
		Namespace: "dev.sbxr.test",
		Timeout:   100 * time.Millisecond,
	}, wrapperPath, "")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})

	started := time.Now()

	_, err = store.Read(t.Context(), "dev.sbxr.test.item", "account")
	if failureCode(err) != "timeout" {
		t.Fatalf("Read() code = %q, want timeout", failureCode(err))
	}

	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("Read() took %s, want at most 1s", elapsed)
	}
}

func TestStoreClose(t *testing.T) {
	t.Parallel()

	helperPath := buildHelper(t)

	store, err := openWithHelper(t.Context(), Options{
		Namespace: "dev.sbxr.test",
		Timeout:   time.Second,
	}, helperPath, "")
	if err != nil {
		t.Fatal(err)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Read(t.Context(), "service", "account"); failureCode(err) != "closed" {
		t.Fatalf("Read() code = %q, want closed", failureCode(err))
	}
}

func buildHelper(t *testing.T) string {
	t.Helper()

	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	root := filepath.Clean(filepath.Join(workingDirectory, "..", "..", "..", ".."))
	helperPath := filepath.Join(t.TempDir(), helperName)
	command := exec.CommandContext(
		t.Context(),
		"go",
		"build",
		"-o",
		helperPath,
		"./internal/platform/darwin/secretstore/cmd/sbxr-keychain-helper",
	)

	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build helper: %v\n%s", err, output)
	}

	return helperPath
}

func createKeychain(t *testing.T) (string, string) {
	t.Helper()

	keychainPath := filepath.Join(t.TempDir(), "test.keychain-db")
	password := "sbxr-test-" + randomSuffix(t)
	runSecurity(t, "create-keychain", "-p", password, keychainPath)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		command := exec.CommandContext(ctx, securityTool, "delete-keychain", keychainPath)
		if output, err := command.CombinedOutput(); err != nil {
			t.Errorf("delete temporary keychain: %v\n%s", err, output)
		}
	})
	runSecurity(t, "set-keychain-settings", "-lut", "3600", keychainPath)
	runSecurity(t, "unlock-keychain", "-p", password, keychainPath)

	return keychainPath, password
}

func runSecurity(t *testing.T, args ...string) {
	t.Helper()

	command := exec.CommandContext(t.Context(), securityTool, args...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("security %v: %v\n%s", args, err, output)
	}
}

func randomSuffix(t *testing.T) string {
	t.Helper()

	var data [12]byte
	if _, err := rand.Read(data[:]); err != nil {
		t.Fatal(err)
	}

	return hex.EncodeToString(data[:])
}

func failureCode(err error) string {
	failure, ok := errors.AsType[*Failure](err)
	if !ok {
		return ""
	}

	return failure.Code
}
