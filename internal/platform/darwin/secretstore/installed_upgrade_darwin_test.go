package secretstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/state"
	"golang.org/x/sys/unix"
)

const (
	archiveTestHost       = "archive-upgrade"
	archiveTestCredential = "synthetic"
	archiveTestAccount    = "credential"
	archiveTestSecret     = "approval-value"
)

type archiveDaemonProcess struct {
	command *exec.Cmd
	done    chan struct{}
	logPath string
	once    sync.Once
	waitErr error
}

func TestReleaseArchiveInstalledUpgrade(t *testing.T) {
	requireKeychainTests(t)

	t.Parallel()

	root := t.TempDir()
	home := shortArchiveHome(t)
	keychainPath, _ := createKeychain(t)
	service := "dev.sbxr.archive." + randomSuffix(t)
	pinnedHelper := buildHelper(t)

	createFixtureItem(t, pinnedHelper, keychainPath, service, archiveTestAccount)
	writeArchiveDaemonState(t, home, keychainPath, service, archiveTestAccount)

	oldInstall := filepath.Join(root, "archive-v1")
	newInstall := filepath.Join(root, "archive-v2")
	oldBinary := installReleaseArchive(t, oldInstall, "archive-v1", pinnedHelper)
	newBinary := installReleaseArchive(t, newInstall, "archive-v2", pinnedHelper)

	assertDifferentFileDigests(t, oldBinary, newBinary)
	assertMatchingFileDigests(
		t,
		filepath.Join(oldInstall, "libexec", "sbxr", helperName),
		filepath.Join(newInstall, "libexec", "sbxr", helperName),
		helperSHA256,
	)

	oldDaemon := startArchiveDaemon(t, oldBinary, home)
	assertArchiveDaemonVersion(t, oldBinary, home, "archive-v1")
	assertArchiveCredentialRead(t, oldBinary, home)
	oldDaemon.stop(t)

	if err := os.RemoveAll(oldInstall); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(oldInstall); !os.IsNotExist(err) {
		t.Fatalf("old release archive stat after removal = %v, want not exist", err)
	}

	newDaemon := startArchiveDaemon(t, newBinary, home)
	assertArchiveDaemonVersion(t, newBinary, home, "archive-v2")
	assertArchiveCredentialRead(t, newBinary, home)
	newDaemon.stop(t)
}

func TestReleaseArchiveChangedHelperDeniesWithoutRepairOrFallback(t *testing.T) {
	requireKeychainTests(t)

	t.Parallel()

	root := t.TempDir()
	home := shortArchiveHome(t)
	keychainPath, _ := createKeychain(t)
	service := "dev.sbxr.changed." + randomSuffix(t)
	pinnedHelper := buildHelper(t)
	changedHelper := buildHelperWithMarker(t, "changed-"+randomSuffix(t))

	createFixtureItem(t, pinnedHelper, keychainPath, service, archiveTestAccount)
	writeArchiveDaemonState(t, home, keychainPath, service, archiveTestAccount)

	binary := installReleaseArchive(t, filepath.Join(root, "changed"), "changed-helper", changedHelper)
	installedHelper := filepath.Join(filepath.Dir(binary), "..", "libexec", "sbxr", helperName)

	beforeDigest, err := fileSHA256(installedHelper)
	if err != nil {
		t.Fatal(err)
	}

	if beforeDigest == helperSHA256 {
		t.Fatal("changed helper unexpectedly matches the pinned digest")
	}

	configPath := filepath.Join(home, ".config", "sbxr", "hosts", archiveTestHost+".yaml")

	configBefore, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}

	daemon := startArchiveDaemon(t, binary, home)
	output, commandErr := runArchiveCLI(t, binary, home, archiveCredentialArgs()...)
	daemon.stop(t)

	if commandErr == nil {
		t.Fatalf("changed helper credential read succeeded: %s", output)
	}

	if !bytes.Contains(output, []byte(failureMessage(failureHelperIntegrity))) {
		t.Fatalf("changed helper error = %q, want helper integrity denial", output)
	}

	if bytes.Contains(output, []byte(archiveTestSecret)) {
		t.Fatal("changed helper denial exposed the synthetic secret")
	}

	afterDigest, err := fileSHA256(installedHelper)
	if err != nil {
		t.Fatal(err)
	}

	if afterDigest != beforeDigest {
		t.Fatalf("changed helper digest after denial = %s, want unchanged %s", afterDigest, beforeDigest)
	}

	configAfter, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(configAfter, configBefore) {
		t.Fatal("changed helper denial rewrote the single-source credential configuration")
	}
}

func TestReleaseArchiveQuarantinedHelper(t *testing.T) {
	requireKeychainTests(t)

	t.Parallel()

	root := t.TempDir()
	home := shortArchiveHome(t)
	keychainPath, _ := createKeychain(t)
	service := "dev.sbxr.quarantine." + randomSuffix(t)
	pinnedHelper := buildHelper(t)

	createFixtureItem(t, pinnedHelper, keychainPath, service, archiveTestAccount)
	writeArchiveDaemonState(t, home, keychainPath, service, archiveTestAccount)

	binary := installReleaseArchive(t, filepath.Join(root, "quarantined"), "quarantined", pinnedHelper)
	installedHelper := filepath.Join(filepath.Dir(binary), "..", "libexec", "sbxr", helperName)
	quarantine := []byte("0081;00000000;sbxr-keychain-test;00000000-0000-0000-0000-000000000000")

	if err := unix.Setxattr(installedHelper, "com.apple.quarantine", quarantine, 0); err != nil {
		t.Fatalf("set helper quarantine attribute: %v", err)
	}

	daemon := startArchiveDaemon(t, binary, home)
	output, commandErr := runArchiveCLI(t, binary, home, archiveCredentialArgs()...)
	daemon.stop(t)

	if commandErr == nil {
		assertArchiveCredentialOutput(t, output)
	} else if !bytes.Contains(output, []byte(failureMessage(failureLaunch))) {
		t.Fatalf("quarantined helper error = %q, want success or launch denial", output)
	}

	if bytes.Contains(output, []byte(archiveTestSecret)) {
		t.Fatal("quarantined helper case exposed the synthetic secret")
	}

	gotQuarantine := readXattr(t, installedHelper, "com.apple.quarantine")
	if !bytes.Equal(gotQuarantine, quarantine) {
		t.Fatalf("helper quarantine attribute = %q, want %q", gotQuarantine, quarantine)
	}
}

func installReleaseArchive(t *testing.T, directory string, version string, helperSource string) string {
	t.Helper()

	binary := filepath.Join(directory, "bin", "sbxr")
	libexec := filepath.Join(directory, "libexec", "sbxr")

	for _, path := range []string{filepath.Dir(binary), libexec} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	buildArchiveBinary(t, binary, version)
	installTestHelper(t, helperSource, libexec)

	for _, name := range []string{"libkrun.1.dylib", "kernel", "initramfs.cpio", "root.ext4"} {
		if err := os.WriteFile(
			filepath.Join(libexec, name),
			[]byte("not used by this stopped-host gate\n"),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(
		filepath.Join(libexec, "manifest.json"),
		[]byte("{\"kernel_format\":\"raw\"}\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	return binary
}

func buildArchiveBinary(t *testing.T, output string, version string) {
	t.Helper()

	root := repositoryRoot(t)
	command := exec.CommandContext(
		t.Context(),
		"go",
		"build",
		"-trimpath",
		"-buildvcs=false",
		"-ldflags=-s -w -buildid= -X main.version="+version,
		"-o",
		output,
		"./cmd/sbxr",
	)
	command.Dir = root

	command.Env = append(os.Environ(), "CGO_ENABLED=0")

	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build archive daemon %s: %v\n%s", version, err, output)
	}
}

func writeArchiveDaemonState(
	t *testing.T,
	home string,
	keychainPath string,
	service string,
	account string,
) {
	t.Helper()

	configDir := filepath.Join(home, ".config", "sbxr")
	hostDir := filepath.Join(configDir, "hosts")

	if err := os.MkdirAll(hostDir, 0o700); err != nil {
		t.Fatal(err)
	}

	global := "version: 1\ndefault_host: " + archiveTestHost + "\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(global), 0o600); err != nil {
		t.Fatal(err)
	}

	host := fmt.Sprintf(`version: 1
credentials:
  - name: %s
    domain: example.com
    header: Authorization
    template: "Bearer {secret}"
    source:
      keychain:
        keychain: %q
        service: %s
        account: %s
`, archiveTestCredential, keychainPath, service, account)
	if err := os.WriteFile(filepath.Join(hostDir, archiveTestHost+".yaml"), []byte(host), 0o600); err != nil {
		t.Fatal(err)
	}

	stateDirectory := filepath.Join(home, ".local", "state", "sbxr")
	repository := state.NewVMs(stateDirectory)

	if err := repository.Write(t.Context(), archiveTestHost, state.VM{
		HostID:                "archive-upgrade-host",
		CAProvisionPending:    false,
		CAProvisionStore:      "",
		Generation:            1,
		CAPublishedGeneration: 0,
		DesiredRunning:        false,
		GuestBootID:           "",
		Processes:             []state.ProcessIdentity{},
	}); err != nil {
		t.Fatal(err)
	}
}

func startArchiveDaemon(t *testing.T, binary string, home string) *archiveDaemonProcess {
	t.Helper()

	logPath := filepath.Join(home, "daemon-"+filepath.Base(filepath.Dir(filepath.Dir(binary)))+".log")

	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), binary, "__daemon")
	command.Env = archiveEnvironment(home)
	command.Stdin = nil
	command.Stdout = logFile
	command.Stderr = logFile
	command.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}

	if err := command.Start(); err != nil {
		_ = logFile.Close()

		t.Fatal(err)
	}

	process := &archiveDaemonProcess{
		command: command,
		done:    make(chan struct{}),
		logPath: logPath,
		once:    sync.Once{},
		waitErr: nil,
	}
	go func() {
		process.waitErr = command.Wait()
		close(process.done)

		_ = logFile.Close()
	}()

	t.Cleanup(func() {
		process.stop(t)
	})

	socketPath := filepath.Join(home, ".sbxr", "run", "daemon.sock")
	deadline := time.Now().Add(15 * time.Second)

	for time.Now().Before(deadline) {
		select {
		case <-process.done:
			t.Fatalf(
				"archive daemon exited before readiness: %v\n%s",
				process.waitErr,
				readArchiveLog(t, logPath),
			)
		default:
		}

		if _, err := os.Stat(socketPath); err == nil {
			return process
		}

		time.Sleep(25 * time.Millisecond)
	}

	t.Fatalf("archive daemon did not create %s\n%s", socketPath, readArchiveLog(t, logPath))

	return nil
}

func (process *archiveDaemonProcess) stop(t *testing.T) {
	t.Helper()

	process.once.Do(func() {
		if err := process.command.Process.Signal(syscall.SIGTERM); err != nil &&
			!strings.Contains(err.Error(), "process already finished") {
			t.Errorf("signal archive daemon: %v", err)
		}

		select {
		case <-process.done:
			if process.waitErr != nil {
				t.Errorf("archive daemon exit: %v\n%s", process.waitErr, readArchiveLog(t, process.logPath))
			}
		case <-time.After(15 * time.Second):
			_ = process.command.Process.Kill()
			t.Errorf("archive daemon did not stop after SIGTERM\n%s", readArchiveLog(t, process.logPath))
		}
	})
}

func assertArchiveCredentialRead(t *testing.T, binary string, home string) {
	t.Helper()

	output, err := runArchiveCLI(t, binary, home, archiveCredentialArgs()...)
	if err != nil {
		t.Fatalf("test archive credential: %v\n%s", err, output)
	}

	assertArchiveCredentialOutput(t, output)
}

func assertArchiveCredentialOutput(t *testing.T, output []byte) {
	t.Helper()

	var result struct {
		Success bool   `json:"success"`
		Source  string `json:"source"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode credential result: %v\n%s", err, output)
	}

	if !result.Success || result.Source != "keychain" {
		t.Fatalf("credential result = %#v, want successful keychain source", result)
	}

	if bytes.Contains(output, []byte(archiveTestSecret)) {
		t.Fatal("credential result exposed the synthetic secret")
	}
}

func assertArchiveDaemonVersion(t *testing.T, binary string, home string, want string) {
	t.Helper()

	output, err := runArchiveCLI(t, binary, home, "daemon", "status", "--json")
	if err != nil {
		t.Fatalf("read archive daemon version: %v\n%s", err, output)
	}

	var result struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode archive daemon status: %v\n%s", err, output)
	}

	if result.Version != want {
		t.Fatalf("archive daemon version = %q, want %q", result.Version, want)
	}
}

func archiveCredentialArgs() []string {
	return []string{
		"cred",
		"test",
		archiveTestCredential,
		"--host",
		archiveTestHost,
		"--json",
	}
}

func runArchiveCLI(t *testing.T, binary string, home string, args ...string) ([]byte, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	command := exec.CommandContext(ctx, binary, args...)
	command.Env = archiveEnvironment(home)

	output, err := command.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("run archive CLI: %w", err)
	}

	return output, nil
}

func archiveEnvironment(home string) []string {
	environment := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR":
			continue
		default:
			environment = append(environment, entry)
		}
	}

	return append(environment, "HOME="+home)
}

func shortArchiveHome(t *testing.T) string {
	t.Helper()

	parent, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	home, err := os.MkdirTemp(parent, ".sx-") //nolint:usetesting // t.TempDir can exceed the macOS Unix socket limit.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})

	return home
}

func assertDifferentFileDigests(t *testing.T, first string, second string) {
	t.Helper()

	firstDigest, err := fileSHA256(first)
	if err != nil {
		t.Fatal(err)
	}

	secondDigest, err := fileSHA256(second)
	if err != nil {
		t.Fatal(err)
	}

	if firstDigest == secondDigest {
		t.Fatalf("archive daemon digests are equal: %s", firstDigest)
	}
}

func assertMatchingFileDigests(t *testing.T, first string, second string, want string) {
	t.Helper()

	firstDigest, err := fileSHA256(first)
	if err != nil {
		t.Fatal(err)
	}

	secondDigest, err := fileSHA256(second)
	if err != nil {
		t.Fatal(err)
	}

	if firstDigest != want || secondDigest != want {
		t.Fatalf("archive helper digests = %s and %s, want %s", firstDigest, secondDigest, want)
	}
}

func readXattr(t *testing.T, path string, name string) []byte {
	t.Helper()

	size, err := unix.Getxattr(path, name, nil)
	if err != nil {
		t.Fatal(err)
	}

	value := make([]byte, size)

	read, err := unix.Getxattr(path, name, value)
	if err != nil {
		t.Fatal(err)
	}

	return value[:read]
}

func readArchiveLog(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		return []byte(err.Error())
	}

	return data
}
