package secretstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const securityTool = "/usr/bin/security"

func TestPinnedHelperArtifactDataOnly(t *testing.T) {
	t.Parallel()

	root := repositoryRoot(t)

	artifact := filepath.Join(
		root,
		"packaging",
		"keychain-helper",
		"v"+helperVersion,
		"darwin-arm64",
		helperName,
	)

	digest, err := fileSHA256(artifact)
	if err != nil {
		t.Fatal(err)
	}

	if digest != helperSHA256 {
		t.Fatalf("pinned helper digest = %s, want %s", digest, helperSHA256)
	}

	artifactBytes, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(artifactBytes, []byte("/Users/")) {
		t.Fatal("pinned helper contains a local /Users/ path")
	}

	artifactIdentity, err := testHelperArtifact(artifact)
	if err != nil {
		t.Fatal(err)
	}

	if err := validateHelper(artifact, artifactIdentity); err != nil {
		t.Fatalf("pinned helper path validation: %v", err)
	}

	unsupported := artifactIdentity

	unsupported.protocol = supportedProtocolMax + 1
	if code := failureCode(validateHelper(artifact, unsupported)); code != failureProtocolMismatch {
		t.Fatalf("unsupported helper protocol code = %q, want %s", code, failureProtocolMismatch)
	}

	buildConfig, err := os.ReadFile(filepath.Join(root, "mise.toml"))
	if err != nil {
		t.Fatal(err)
	}

	required := []string{
		`SBXR_KEYCHAIN_HELPER_VERSION = "` + helperVersion + `"`,
		`SBXR_KEYCHAIN_HELPER_PROTOCOL = "` + fmt.Sprint(helperProtocol) + `"`,
		`SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64 = "` + helperSHA256 + `"`,
	}
	for _, value := range required {
		if !strings.Contains(string(buildConfig), value) {
			t.Fatalf("mise.toml is missing %q", value)
		}
	}

	helperSource, err := os.ReadFile(
		filepath.Join(
			root,
			"internal",
			"platform",
			"darwin",
			"secretstore",
			"cmd",
			"sbxr-keychain-helper",
			"main_darwin.go",
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	source := string(helperSource)
	suppression := strings.Index(source, "api.secSetUserInteractionAllowed(0)")

	dispatch := strings.Index(source, "switch command.Operation")
	if suppression < 0 || dispatch < 0 || suppression > dispatch {
		t.Fatal("helper does not suppress process interaction before operation dispatch")
	}

	if count := strings.Count(source, `"kSecUseAuthenticationUIFail"`); count != 2 {
		t.Fatalf("helper UI-fail control count = %d, want 2 shared mutation/query paths", count)
	}

	if strings.Contains(source, "/usr/bin/security") || strings.Contains(source, "os/exec") {
		t.Fatal("helper source contains a forbidden security-tool fallback")
	}

	builder, err := os.ReadFile(filepath.Join(root, "packaging", "build-keychain-helper"))
	if err != nil {
		t.Fatal(err)
	}

	for _, required := range []string{
		"GOOS=darwin",
		"GOARCH=arm64",
		"CGO_ENABLED=0",
		"-trimpath",
		"-buildvcs=false",
		"-ldflags='-s -w -buildid='",
	} {
		if !strings.Contains(string(builder), required) {
			t.Fatalf("helper builder is missing %q", required)
		}
	}

	if bytes.Contains(builder, []byte("codesign")) ||
		bytes.Contains(builder, []byte("sign-keychain-helper")) {
		t.Fatal("helper builder applies an extra code signature")
	}
}

func TestStoreRealTemporaryKeychain(t *testing.T) {
	requireKeychainTests(t)

	t.Parallel()

	helperPath := buildHelper(t)
	keychainPath, password := createKeychain(t)
	namespace := "dev.sbxr.test." + randomSuffix(t)
	service := namespace + ".ca"
	account := "host-1"

	store, err := openWithHelper(t.Context(), Options{
		Namespace:    namespace,
		KeychainPath: "",
		Timeout:      2 * time.Second,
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
	fixtureHelper := buildFixtureHelper(t)
	createFixtureItem(t, fixtureHelper, keychainPath, service, approvalAccount)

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
	if err := store.Create(t.Context(), service, lockedAccount, []byte("locked-value")); err != nil {
		t.Fatal(err)
	}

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

func TestStoreIdenticalHelperBytesSurviveRelocation(t *testing.T) {
	requireKeychainTests(t)

	t.Parallel()

	root := repositoryRoot(t)

	artifact := filepath.Join(
		root,
		"packaging",
		"keychain-helper",
		"v"+helperVersion,
		"darwin-arm64",
		helperName,
	)
	verifyHelperSignature(t, artifact, "dev.sbxr.keychain-helper")

	if digest, err := fileSHA256(artifact); err != nil || digest != helperSHA256 {
		t.Fatalf("pinned helper digest = %q, %v", digest, err)
	}

	firstPath := installTestHelper(t, artifact, filepath.Join(t.TempDir(), "v1", "libexec", "sbxr"))
	secondRoot := t.TempDir()
	secondPath := installTestHelper(t, artifact, filepath.Join(secondRoot, "v2", "libexec", "sbxr"))
	keychainPath, _ := createKeychain(t)
	namespace := "dev.sbxr.test." + randomSuffix(t)
	service := namespace + ".ca"
	account := "host-upgrade"
	value := []byte("stable helper owned item")

	first, err := openWithHelper(t.Context(), Options{
		Namespace:    namespace,
		KeychainPath: "",
		Timeout:      2 * time.Second,
	}, firstPath, keychainPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := first.Create(t.Context(), service, account, value); err != nil {
		t.Fatal(err)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.RemoveAll(filepath.Dir(filepath.Dir(filepath.Dir(firstPath)))); err != nil {
		t.Fatal(err)
	}

	second, err := openWithHelper(t.Context(), Options{
		Namespace:    namespace,
		KeychainPath: "",
		Timeout:      2 * time.Second,
	}, secondPath, keychainPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Error(err)
		}
	})

	got, err := second.Read(t.Context(), service, account)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, value) {
		t.Fatalf("read after installed upgrade = %q, want %q", got, value)
	}
}

func verifyHelperSignature(t *testing.T, path, identifier string) {
	t.Helper()

	verify := exec.CommandContext(t.Context(), "/usr/bin/codesign", "--verify", "--strict", path)
	if output, err := verify.CombinedOutput(); err != nil {
		t.Fatalf("verify helper signature: %v\n%s", err, output)
	}

	display := exec.CommandContext(t.Context(), "/usr/bin/codesign", "--display", "--verbose=4", path)

	output, err := display.CombinedOutput()
	if err != nil {
		t.Fatalf("inspect helper signature: %v\n%s", err, output)
	}

	if !strings.Contains(string(output), "Identifier="+identifier+"\n") {
		t.Fatalf("helper signature does not contain identifier %q", identifier)
	}
}

func TestStoreRebuildAndChangedIdentityDenial(t *testing.T) {
	requireKeychainTests(t)

	t.Parallel()

	firstPath := buildProductionHelper(t)
	rebuildPath := buildProductionHelper(t)

	firstBytes, err := os.ReadFile(firstPath)
	if err != nil {
		t.Fatal(err)
	}

	rebuildBytes, err := os.ReadFile(rebuildPath)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(firstBytes, rebuildBytes) {
		t.Fatal("independent helper rebuilds did not produce identical final bytes")
	}

	root := repositoryRoot(t)
	artifactPath := filepath.Join(
		root,
		"packaging",
		"keychain-helper",
		"v"+helperVersion,
		"darwin-arm64",
		helperName,
	)

	artifactBytes, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(firstBytes, artifactBytes) {
		t.Fatal("independent production build does not match the pinned final helper artifact")
	}

	changedPath := buildHelperWithMarker(t, "identity-v2")

	changedBytes, err := os.ReadFile(changedPath)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Equal(firstBytes, changedBytes) {
		t.Fatal("changed helper kept the old final bytes")
	}

	keychainPath, _ := createKeychain(t)
	namespace := "dev.sbxr.test." + randomSuffix(t)
	service := namespace + ".ca"
	account := "host-changed-helper"
	value := []byte("identity transition value")

	first, err := openWithHelper(t.Context(), Options{
		Namespace:    namespace,
		KeychainPath: "",
		Timeout:      2 * time.Second,
	}, firstPath, keychainPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := first.Create(t.Context(), service, account, value); err != nil {
		t.Fatal(err)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	changed, err := openWithHelper(t.Context(), Options{
		Namespace:    namespace,
		KeychainPath: "",
		Timeout:      2 * time.Second,
	}, changedPath, keychainPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := changed.Close(); err != nil {
			t.Error(err)
		}
	})

	if _, err := changed.Read(t.Context(), service, account); failureCode(err) != failureApprovalRequired {
		t.Fatalf("changed helper Read() code = %q, want %s", failureCode(err), failureApprovalRequired)
	}

	if err := changed.Delete(t.Context(), service, account); failureCode(err) != failureApprovalRequired {
		t.Fatalf("changed helper Delete() code = %q, want %s", failureCode(err), failureApprovalRequired)
	}

	got, err := firstRead(t, firstPath, keychainPath, namespace, service, account)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, value) {
		t.Fatalf("original helper read after changed-helper denial = %q, want %q", got, value)
	}
}

func TestStoreHardDeadlineKillsStoppedHelper(t *testing.T) {
	requireKeychainTests(t)

	t.Parallel()

	helperPath := buildHelper(t)
	wrapperPath := filepath.Join(t.TempDir(), "stopped-helper")

	script := "#!/bin/sh\nkill -STOP $$\nexec " + helperPath + "\n"
	if err := os.WriteFile(wrapperPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	store, err := openWithHelper(t.Context(), Options{
		Namespace:    "dev.sbxr.test",
		KeychainPath: "",
		Timeout:      100 * time.Millisecond,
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
	requireKeychainTests(t)

	t.Parallel()

	helperPath := buildHelper(t)

	store, err := openWithHelper(t.Context(), Options{
		Namespace:    "dev.sbxr.test",
		KeychainPath: "",
		Timeout:      time.Second,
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

	root := repositoryRoot(t)
	source := filepath.Join(
		root,
		"packaging",
		"keychain-helper",
		"v"+helperVersion,
		"darwin-arm64",
		helperName,
	)

	return installTestHelper(t, source, t.TempDir())
}

func buildProductionHelper(t *testing.T) string {
	t.Helper()

	root := repositoryRoot(t)
	helperPath := filepath.Join(t.TempDir(), helperName)
	command := exec.CommandContext(
		t.Context(),
		filepath.Join(root, "packaging", "build-keychain-helper"),
		helperPath,
	)

	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build production helper: %v\n%s", err, output)
	}

	return helperPath
}

func buildHelperWithMarker(t *testing.T, marker string) string {
	t.Helper()

	root := repositoryRoot(t)
	helperPath := filepath.Join(t.TempDir(), helperName)
	command := exec.CommandContext(
		t.Context(),
		"go",
		"build",
		"-trimpath",
		"-buildvcs=false",
		"-ldflags=-s -w -buildid= -X main.helperBuildMarker="+marker,
		"-o",
		helperPath,
		"./internal/platform/darwin/secretstore/cmd/sbxr-keychain-helper",
	)

	command.Env = append(os.Environ(), "CGO_ENABLED=0")

	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build helper: %v\n%s", err, output)
	}

	return helperPath
}

func repositoryRoot(t *testing.T) string {
	t.Helper()

	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	return filepath.Clean(filepath.Join(workingDirectory, "..", "..", "..", ".."))
}

func installTestHelper(t *testing.T, source string, directory string) string {
	t.Helper()

	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(directory, helperName)
	if err := os.WriteFile(path, content, 0o700); err != nil {
		t.Fatal(err)
	}

	return path
}

func firstRead(
	t *testing.T,
	helperPath string,
	keychainPath string,
	namespace string,
	service string,
	account string,
) ([]byte, error) {
	t.Helper()

	store, err := openWithHelper(t.Context(), Options{
		Namespace:    namespace,
		KeychainPath: "",
		Timeout:      2 * time.Second,
	}, helperPath, keychainPath)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = store.Close()
	}()

	return store.Read(t.Context(), service, account)
}

func buildFixtureHelper(t *testing.T) string {
	t.Helper()

	return buildHelperWithMarker(t, "fixture-"+randomSuffix(t))
}

func createFixtureItem(
	t *testing.T,
	helperPath string,
	keychainPath string,
	service string,
	account string,
) {
	t.Helper()

	request, err := json.Marshal(helperRequest{
		Operation:    "create",
		KeychainPath: keychainPath,
		Service:      service,
		Account:      account,
		Value:        []byte("approval-value"),
	})
	if err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), helperPath)
	command.Env = []string{}
	command.Stdin = bytes.NewReader(request)

	output, err := command.Output()
	if err != nil {
		t.Fatalf("run keychain fixture helper: %v", err)
	}

	var response helperResponse
	if err := json.Unmarshal(output, &response); err != nil {
		t.Fatalf("decode keychain fixture response: %v", err)
	}

	if response.Code != "" {
		t.Fatalf("create keychain fixture item: %s", response.Code)
	}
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

	if len(args) == 0 {
		t.Fatal("security command is empty")
	}

	switch args[0] {
	case "create-keychain", "delete-keychain", "lock-keychain",
		"set-keychain-settings", "unlock-keychain":
	default:
		t.Fatalf("security command %q is forbidden in tests", args[0])
	}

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

func requireKeychainTests(t *testing.T) {
	t.Helper()

	if os.Getenv("SBXR_KEYCHAIN_TESTS") != "1" || os.Getenv("CI") != "true" {
		t.Skip("real keychain tests require SBXR_KEYCHAIN_TESTS=1 in isolated hosted macOS CI")
	}
}
