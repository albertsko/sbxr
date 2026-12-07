package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/assert"
)

// The test binary runs itself as a helper process, because crashes and
// failed assertions end the process.
const (
	envCase     = "SBXR_CMD_TEST_CASE"
	envCrashDir = "SBXR_CMD_TEST_CRASH_DIR"

	caseClean  = "clean"
	casePanic  = "panic"
	caseAssert = "assert"

	exitReturned = 3 // exitReturned means the helper case returned instead of crashing.
	exitPanic    = 2 // exitPanic is the exit status of the Go runtime after an uncaught panic.

	panicMessage = "runtime crash test"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && (os.Args[1] == "__vm-host" || os.Args[1] == daemonProcessCommand) {
		main()
		os.Exit(0)
	}

	name := os.Getenv(envCase)
	if name == "" {
		os.Exit(m.Run())
	}

	f, err := openCrashFile(os.Getenv(envCrashDir))
	if err != nil {
		panic(err)
	}

	switch name {
	case caseClean:
		err = removeEmptyCrashFile(f)
		if err != nil {
			panic(err)
		}
	case casePanic:
		panic(panicMessage)
	case caseAssert:
		assert.That(false, "crash file test", "host", "dev")
	}

	os.Exit(exitReturned)
}

type crashResult struct {
	code   int
	stderr string
	files  []string
	dir    string
}

func runCrashHelper(t *testing.T, name string) crashResult {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "crash")

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")

	cmd.Env = append(os.Environ(), envCase+"="+name, envCrashDir+"="+dir)

	var stderr bytes.Buffer

	cmd.Stderr = &stderr

	err := cmd.Run()

	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		t.Fatalf("run helper: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read crash directory: %v", err)
	}

	res := crashResult{code: cmd.ProcessState.ExitCode(), stderr: stderr.String(), files: nil, dir: dir}
	for _, e := range entries {
		res.files = append(res.files, filepath.Join(dir, e.Name()))
	}

	t.Logf("helper %s exited %d, stderr:\n%s", name, res.code, res.stderr)

	return res
}

func readOnlyCrashFile(t *testing.T, res crashResult) string {
	t.Helper()

	if len(res.files) != 1 {
		t.Fatalf("crash files = %q, want exactly one", res.files)
	}

	for path, want := range map[string]os.FileMode{res.dir: 0o700, res.files[0]: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}

		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %v, want %v", path, got, want)
		}
	}

	data, err := os.ReadFile(res.files[0])
	if err != nil {
		t.Fatalf("read crash file: %v", err)
	}

	return string(data)
}

func TestRuntimePanicWritesCrashFile(t *testing.T) {
	t.Parallel()

	res := runCrashHelper(t, casePanic)
	if res.code != exitPanic {
		t.Fatalf("exit code = %d, want %d", res.code, exitPanic)
	}

	crash := readOnlyCrashFile(t, res)
	for _, want := range []string{"panic: " + panicMessage, "goroutine "} {
		if !strings.Contains(crash, want) {
			t.Errorf("crash file lacks %q:\n%s", want, crash)
		}

		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr lacks %q", want)
		}
	}
}

func TestFailedAssertionWritesCrashFile(t *testing.T) {
	t.Parallel()

	res := runCrashHelper(t, caseAssert)
	if res.code != assert.ExitCode {
		t.Fatalf("exit code = %d, want %d", res.code, assert.ExitCode)
	}

	crash := readOnlyCrashFile(t, res)
	if crash != res.stderr {
		t.Errorf("crash file differs from stderr:\n%s", crash)
	}

	if !strings.Contains(crash, `msg="crash file test" host=dev`) {
		t.Errorf("crash file lacks the assertion:\n%s", crash)
	}
}

func TestCleanRunRemovesCrashFile(t *testing.T) {
	t.Parallel()

	res := runCrashHelper(t, caseClean)
	if res.code != exitReturned {
		t.Fatalf("exit code = %d, want %d", res.code, exitReturned)
	}

	if len(res.files) != 0 {
		t.Errorf("crash files = %q, want none", res.files)
	}
}

func TestCrashDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	tests := []struct {
		name  string
		state string
		want  string
	}{
		{name: "xdg", state: "/state", want: "/state/sbxr/crash"},
		{name: "unset", state: "", want: filepath.Join(home, ".local", "state", "sbxr", "crash")},
		{name: "relative", state: "state", want: filepath.Join(home, ".local", "state", "sbxr", "crash")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", tt.state)

			got, err := crashDir()
			if err != nil {
				t.Fatalf("crashDir: %v", err)
			}

			if got != tt.want {
				t.Errorf("crashDir() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCrashDirWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("XDG_STATE_HOME", "/state")

	if got, err := crashDir(); err != nil || got != "/state/sbxr/crash" {
		t.Fatalf("crashDir = %q, %v", got, err)
	}

	t.Setenv("XDG_STATE_HOME", "relative")

	if _, err := crashDir(); err == nil {
		t.Fatal("expected missing home error")
	}
}
