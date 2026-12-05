package creds

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	commandHelperTestRun         = "-test.run=^TestCommandSourceHelperProcess$"
	testLinux                    = "linux"
	testRuntimeDirectory         = "/run/user/1000"
	testRuntimeDirectoryVariable = "XDG_RUNTIME_DIR=/run/user/1000"
)

func TestCommandSourceRunsWithClosedStdin(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	script := writeExecutable(t, dir, "source", `#!/bin/sh
if read -r ignored; then
  exit 20
fi
printf 'resolved-value\r\n'
`)

	source, err := NewCommandSource([]string{script}, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	value, err := source.Resolve(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if got := string(value); got != "resolved-value" {
		t.Errorf("resolved value = %q, want %q", got, "resolved-value")
	}
}

func TestCommandSourcePassesExactEnvironment(t *testing.T) {
	t.Parallel()

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	source, err := NewCommandSource(
		[]string{executable, commandHelperTestRun, "--", "environment", "unused"},
		5*time.Second,
	)
	if err != nil {
		t.Fatal(err)
	}

	value, err := source.Resolve(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	var actual []string
	if err := json.Unmarshal(value, &actual); err != nil {
		t.Fatal(err)
	}

	expected := expectedCurrentCommandEnvironment(t)

	slices.Sort(actual)
	slices.Sort(expected)

	if !slices.Equal(actual, expected) {
		t.Errorf("helper environment = %q, want exactly %q", actual, expected)
	}
}

func expectedCurrentCommandEnvironment(t *testing.T) []string {
	t.Helper()

	account, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}

	expected := []string{commandEnvironmentLanguage, commandEnvironmentLocale, commandEnvironmentPath}
	if account.HomeDir != "" {
		expected = append(expected, commandHomeVariable+"="+account.HomeDir)
	}

	if account.Username != "" {
		expected = append(
			expected,
			commandUserVariable+"="+account.Username,
			commandLognameVariable+"="+account.Username,
		)
	}

	switch runtime.GOOS {
	case "darwin":
		if temporaryDirectory := os.Getenv(commandTemporaryDirectoryVariable); temporaryDirectory != "" {
			expected = append(expected, commandTemporaryDirectoryVariable+"="+temporaryDirectory)
		}
	case testLinux:
		runtimeDirectory := os.Getenv(commandRuntimeDirectoryVariable)
		if runtimeDirectory != "" {
			expected = append(expected, commandRuntimeDirectoryVariable+"="+runtimeDirectory)
		}

		busAddress, busAddressSet := os.LookupEnv(commandBusAddressVariable)
		if !busAddressSet && runtimeDirectory != "" {
			busPath := filepath.Join(runtimeDirectory, "bus")
			if info, statErr := os.Stat(busPath); statErr == nil && info.Mode().Type() == os.ModeSocket {
				busAddress = "unix:path=" + busPath
			}
		}

		if busAddress != "" {
			expected = append(expected, commandBusAddressVariable+"="+busAddress)
		}
	}

	return expected
}

func TestBuildCommandEnvironment(t *testing.T) {
	t.Parallel()

	const (
		home     = "/Users/example"
		username = "example"
	)

	tests := map[string]struct {
		goos           string
		inherited      map[string]string
		socketExists   bool
		want           []string
		wantSocketPath string
	}{
		"macOS session": {
			goos: "darwin",
			inherited: map[string]string{
				commandHomeVariable:               "/untrusted/home",
				commandTemporaryDirectoryVariable: "/private/tmp/session",
				commandRuntimeDirectoryVariable:   "/run/user/501",
				commandBusAddressVariable:         "unix:path=/ignored",
				"AWS_PROFILE":                     "must-not-pass",
			},
			socketExists: false,
			want: []string{
				commandEnvironmentLanguage,
				commandEnvironmentLocale,
				commandEnvironmentPath,
				"HOME=" + home,
				"USER=" + username,
				"LOGNAME=" + username,
				"TMPDIR=/private/tmp/session",
			},
			wantSocketPath: "",
		},
		"Linux explicit bus": {
			goos: testLinux,
			inherited: map[string]string{
				commandTemporaryDirectoryVariable: "/ignored",
				commandRuntimeDirectoryVariable:   testRuntimeDirectory,
				commandBusAddressVariable:         "unix:path=/run/user/1000/custom-bus",
			},
			socketExists: false,
			want: []string{
				commandEnvironmentLanguage,
				commandEnvironmentLocale,
				commandEnvironmentPath,
				"HOME=" + home,
				"USER=" + username,
				"LOGNAME=" + username,
				testRuntimeDirectoryVariable,
				"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/custom-bus",
			},
			wantSocketPath: "",
		},
		"Linux derived bus": {
			goos: testLinux,
			inherited: map[string]string{
				commandRuntimeDirectoryVariable: testRuntimeDirectory,
			},
			socketExists: true,
			want: []string{
				commandEnvironmentLanguage,
				commandEnvironmentLocale,
				commandEnvironmentPath,
				"HOME=" + home,
				"USER=" + username,
				"LOGNAME=" + username,
				testRuntimeDirectoryVariable,
				"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
			},
			wantSocketPath: testRuntimeDirectory + "/bus",
		},
		"Linux missing bus": {
			goos: testLinux,
			inherited: map[string]string{
				commandRuntimeDirectoryVariable: testRuntimeDirectory,
			},
			socketExists: false,
			want: []string{
				commandEnvironmentLanguage,
				commandEnvironmentLocale,
				commandEnvironmentPath,
				"HOME=" + home,
				"USER=" + username,
				"LOGNAME=" + username,
				testRuntimeDirectoryVariable,
			},
			wantSocketPath: testRuntimeDirectory + "/bus",
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var socketPath string

			got := buildCommandEnvironment(
				test.goos,
				home,
				username,
				func(name string) (string, bool) {
					value, ok := test.inherited[name]

					return value, ok
				},
				func(path string) bool {
					socketPath = path

					return test.socketExists
				},
			)

			if !slices.Equal(got, test.want) {
				t.Errorf("buildCommandEnvironment() = %q, want %q", got, test.want)
			}

			if socketPath != test.wantSocketPath {
				t.Errorf("socket path = %q, want %q", socketPath, test.wantSocketPath)
			}
		})
	}
}

func TestCommandSourceRemovesOnlyOneLineEnding(t *testing.T) {
	t.Parallel()

	source, err := NewCommandSource([]string{"/usr/bin/printf", "value\n\n"}, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	value, err := source.Resolve(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if got := string(value); got != "value\n" {
		t.Errorf("resolved value = %q, want one remaining LF", got)
	}
}

func TestCommandSourceRejectsFailureWithoutOutput(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	canary := "command-output-must-not-cross-the-boundary"
	script := writeExecutable(
		t,
		dir,
		"failure",
		"#!/bin/sh\nprintf '%s' '"+canary+"'\nprintf '%s' '"+canary+"' >&2\nexit 17\n",
	)

	source, err := NewCommandSource([]string{script}, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	_, err = source.Resolve(t.Context())
	assertFailureCode(t, err, codeCommandFailed)

	if strings.Contains(err.Error(), canary) {
		t.Errorf("error exposed command output: %q", err)
	}
}

func TestCommandSourceBoundsOutput(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	script := writeExecutable(t, dir, "large", `#!/bin/sh
while :; do
  printf 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx'
done
`)

	source, err := NewCommandSource([]string{script}, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	_, err = source.Resolve(t.Context())
	assertFailureCode(t, err, codeInvalidValue)
}

func TestCommandSourceTimeoutKillsDescendants(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	pidPath := filepath.Join(dir, "child.pid")

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	source, err := NewCommandSource(
		[]string{executable, commandHelperTestRun, "--", "wait", pidPath},
		time.Second,
	)
	if err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	_, err = source.Resolve(t.Context())
	assertFailureCode(t, err, codeTimeout)

	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Errorf("timed-out resolution took %s, want at most 3s", elapsed)
	}

	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}

	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}

	waitForProcessExit(t, pid)
}

func TestCommandSourceKillsDescendantHoldingStdoutAfterParentExit(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	pidPath := filepath.Join(dir, "child.pid")

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	source, err := NewCommandSource(
		[]string{executable, commandHelperTestRun, "--", "exit", pidPath},
		3*time.Second,
	)
	if err != nil {
		t.Fatal(err)
	}

	started := time.Now()

	value, err := source.Resolve(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("resolution took %s, pipe cleanup was not bounded", elapsed)
	}

	if got := string(value); !strings.Contains(got, "resolved") {
		t.Errorf("resolved value = %q, want text from helper", got)
	}

	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}

	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}

	waitForProcessExit(t, pid)
}

//nolint:paralleltest // This subprocess helper must run synchronously before the parent test continues.
func TestCommandSourceHelperProcess(t *testing.T) {
	separator := slices.Index(os.Args, "--")
	if separator < 0 || len(os.Args) != separator+3 {
		return
	}

	mode := os.Args[separator+1]
	pidPath := os.Args[separator+2]

	if mode == "environment" {
		environment, err := json.Marshal(os.Environ())
		if err != nil {
			t.Fatal(err)
		}

		if _, err := os.Stdout.Write(environment); err != nil {
			t.Fatal(err)
		}

		os.Exit(0) //nolint:forbidigo // Exit before the test harness appends PASS to helper stdout.
	}

	child := exec.CommandContext(t.Context(), "/bin/sleep", "60")

	child.Stdout = os.Stdout
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}

	if mode == "exit" {
		_, _ = os.Stdout.WriteString("resolved")
		return
	}

	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestFileSourceReadsCheckedFile(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)

	path := filepath.Join(dir, "credential")
	if err := os.WriteFile(path, []byte("file-value\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	source, err := NewFileSource(path)
	if err != nil {
		t.Fatal(err)
	}

	value, err := source.Resolve(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if got := string(value); got != "file-value" {
		t.Errorf("resolved value = %q, want file-value", got)
	}
}

func TestFileSourceRejectsUnsafeObjects(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)

	safe := filepath.Join(dir, "safe")
	if err := os.WriteFile(safe, []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}

	symlink := filepath.Join(dir, "symlink")
	if err := os.Symlink(safe, symlink); err != nil {
		t.Fatal(err)
	}

	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	badMode := filepath.Join(dir, "bad-mode")
	if err := os.WriteFile(badMode, []byte("unsafe"), 0o640); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(badMode, 0o640); err != nil {
		t.Fatal(err)
	}

	parent := filepath.Join(dir, "writable-parent")
	if err := os.Mkdir(parent, 0o777); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}

	inWritableParent := filepath.Join(parent, "credential")
	if err := os.WriteFile(inWritableParent, []byte("unsafe"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := map[string]string{
		"symlink":         symlink,
		"fifo":            fifo,
		"mode":            badMode,
		"writable parent": inWritableParent,
		"owner and mode":  "/etc/hosts",
	}

	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			source, err := NewFileSource(path)
			if err != nil {
				t.Fatal(err)
			}

			_, err = source.Resolve(t.Context())
			assertFailureCode(t, err, codeUnsafeFile)
		})
	}
}

func TestFileSourceRejectsSymlinkParent(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)

	realParent := filepath.Join(dir, "real")
	if err := os.Mkdir(realParent, 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(realParent, "credential")
	if err := os.WriteFile(path, []byte("unsafe"), 0o600); err != nil {
		t.Fatal(err)
	}

	linkParent := filepath.Join(dir, "linked")
	if err := os.Symlink(realParent, linkParent); err != nil {
		t.Fatal(err)
	}

	source, err := NewFileSource(filepath.Join(linkParent, "credential"))
	if err != nil {
		t.Fatal(err)
	}

	_, err = source.Resolve(t.Context())
	assertFailureCode(t, err, codeUnsafeFile)
}

func TestFileSourceDoesNotReadSymlinkSwapTarget(t *testing.T) {
	t.Parallel()

	dir := physicalTempDir(t)
	path := filepath.Join(dir, "credential")
	safePath := filepath.Join(dir, "safe-next")
	targetPath := filepath.Join(dir, "must-not-read")

	const targetValue = "symlink-race-target"

	if err := os.WriteFile(path, []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(safePath, []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(targetPath, []byte(targetValue), 0o600); err != nil {
		t.Fatal(err)
	}

	source, err := NewFileSource(path)
	if err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})

	var writer sync.WaitGroup
	writer.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}

			_ = os.Remove(safePath)
			if err := os.WriteFile(safePath, []byte("safe"), 0o600); err != nil {
				return
			}

			_ = os.Rename(safePath, path)

			_ = os.Remove(safePath)
			if err := os.Symlink(targetPath, safePath); err != nil {
				return
			}

			_ = os.Rename(safePath, path)
		}
	})
	t.Cleanup(func() {
		close(stop)
		writer.Wait()
	})

	for range 500 {
		value, resolveErr := source.Resolve(t.Context())
		if resolveErr != nil {
			failure, ok := errors.AsType[*Failure](resolveErr)
			if !ok || failure.Code != codeMissing && failure.Code != codeUnsafeFile {
				t.Fatalf("Resolve() error = %v, want transient missing or unsafe_file", resolveErr)
			}

			continue
		}

		if string(value) != "safe" {
			t.Fatalf("Resolve() read swapped target %q", value)
		}
	}
}

func TestFileSourceMissing(t *testing.T) {
	t.Parallel()

	source, err := NewFileSource(filepath.Join(physicalTempDir(t), "missing"))
	if err != nil {
		t.Fatal(err)
	}

	_, err = source.Resolve(t.Context())
	assertFailureCode(t, err, codeMissing)
}

func physicalTempDir(t *testing.T) string {
	t.Helper()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	//nolint:usetesting // Credential path checks reject world-writable ancestors such as /tmp.
	root, err := os.MkdirTemp(
		home,
		".sbxr-creds-test-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})

	dir, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}

	return dir
}

func writeExecutable(t *testing.T, dir, name, body string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	// Hold off forks while the write descriptor is open. A child forked by a parallel test would inherit it until
	// exec, and running this script would then fail with ETXTBSY (golang.org/issue/22315).
	syscall.ForkLock.RLock()

	err := os.WriteFile(path, []byte(body), 0o700)

	syscall.ForkLock.RUnlock()

	if err != nil {
		t.Fatal(err)
	}

	return path
}

func assertFailureCode(t *testing.T, err error, want string) {
	t.Helper()

	failure, ok := errors.AsType[*Failure](err)
	if !ok {
		t.Fatalf("error = %v, want *Failure", err)
	}

	if failure.Code != want {
		t.Fatalf("failure code = %q, want %q", failure.Code, want)
	}
}

func waitForProcessExit(t *testing.T, pid int) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)

	for {
		err := unix.Kill(pid, syscall.Signal(0))
		if errors.Is(err, unix.ESRCH) {
			return
		}

		if err != nil {
			t.Fatalf("check child process %d: %v", pid, err)
		}

		if time.Now().After(deadline) {
			t.Fatalf("child process %d survived command cleanup", pid)
		}

		time.Sleep(10 * time.Millisecond)
	}
}
