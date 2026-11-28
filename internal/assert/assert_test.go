package assert_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/albertsko/sbxr/internal/assert"
)

// The test binary runs itself as a helper process, because a failed
// assertion exits the process.
const (
	envCase      = "SBXR_ASSERT_TEST_CASE"
	envCrashFile = "SBXR_ASSERT_TEST_CRASH_FILE"

	// exitReturned means the helper case returned instead of exiting.
	exitReturned = 3
)

const (
	caseThat        = "that"
	caseEqual       = "equal"
	caseUnreachable = "unreachable"
	caseHTTP        = "http"
	caseRecover     = "recover"
	caseSecret      = "secret"
	caseConcurrent  = "concurrent"
	casePass        = "pass"
	caseNoCrashFile = "no-crash-file"
)

const (
	keyHost     = "host"
	keyCount    = "count"
	keyToken    = "token"
	secretValue = "ghp_do-not-print-me"
	hostDev     = "host=dev"
)

func TestMain(m *testing.M) {
	name := os.Getenv(envCase)
	if name == "" {
		os.Exit(m.Run())
	}

	if path := os.Getenv(envCrashFile); path != "" {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			panic(err)
		}

		assert.SetCrashFile(f)
	}

	runCase(name)
	os.Exit(exitReturned)
}

type redacted string

func (redacted) LogValue() slog.Value { return slog.StringValue("[REDACTED]") }

func runCase(name string) {
	switch name {
	case caseThat, caseNoCrashFile:
		assert.That(false, "host state is inconsistent", keyHost, "dev", keyCount, 3)
	case caseEqual:
		assert.Equal(1, 2, "counts differ", keyHost, "dev")
	case caseUnreachable:
		assert.Unreachable("unknown state", keyHost, "dev")
	case caseHTTP:
		failInHTTPHandler()
	case caseRecover:
		failUnderRecover()
	case caseSecret:
		assert.That(false, "secret detail", keyToken, redacted(secretValue))
	case caseConcurrent:
		failConcurrently()
	case casePass:
		assert.That(true, "true holds")
		assert.Equal("a", "a", "equal strings")
	}
}

func failInHTTPHandler() {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		assert.That(false, "handler invariant", keyHost, "dev")
	}))
	defer server.Close()

	resp, err := http.Get(server.URL) //nolint:noctx // The helper process has no test context.
	if err == nil {
		_ = resp.Body.Close()
	}
}

func failUnderRecover() {
	defer func() {
		_ = recover() //nolint:forbidigo // Proves that recover cannot catch a failed assertion.
	}()

	assert.Unreachable("recovered", keyHost, "dev")
}

func failConcurrently() {
	var wg sync.WaitGroup

	start := make(chan struct{})

	for range 8 {
		wg.Go(func() {
			<-start
			assert.Unreachable("concurrent failure")
		})
	}

	close(start)
	wg.Wait()
}

type result struct {
	code   int
	stdout string
	stderr string
	crash  string
}

func runHelper(t *testing.T, name string, withCrashFile bool) result {
	t.Helper()

	crashPath := ""
	if withCrashFile {
		crashPath = filepath.Join(t.TempDir(), "crash.log")
	}

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")

	cmd.Env = append(os.Environ(), envCase+"="+name, envCrashFile+"="+crashPath)

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()

	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		t.Fatalf("run helper: %v", err)
	}

	res := result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
	t.Logf("helper %s exited %d, stderr:\n%s", name, res.code, res.stderr)

	if crashPath != "" {
		data, err := os.ReadFile(crashPath)
		if err != nil {
			t.Fatalf("read crash file: %v", err)
		}

		res.crash = string(data)
	}

	return res
}

func TestFailedAssertionExits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want []string
	}{
		{name: caseThat, want: []string{`msg="host state is inconsistent"`, hostDev, "count=3", "runCase"}},
		{name: caseEqual, want: []string{`msg="counts differ"`, "got=1", "want=2", hostDev}},
		{name: caseUnreachable, want: []string{`msg="unknown state"`, hostDev}},
		{name: caseHTTP, want: []string{`msg="handler invariant"`, hostDev, "net/http.HandlerFunc.ServeHTTP"}},
		{name: caseRecover, want: []string{`msg=recovered`, "failUnderRecover"}},
		{name: caseSecret, want: []string{"token=[REDACTED]"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			res := runHelper(t, tt.name, true)

			if res.code != assert.ExitCode {
				t.Fatalf("exit code = %d, want %d", res.code, assert.ExitCode)
			}

			if res.stdout != "" {
				t.Errorf("stdout = %q, want empty", res.stdout)
			}

			if res.crash != res.stderr {
				t.Errorf("crash file differs from stderr:\n%s", res.crash)
			}

			want := append([]string{"assertion failed: ", "goroutine "}, tt.want...)
			for _, w := range want {
				if !strings.Contains(res.stderr, w) {
					t.Errorf("stderr lacks %q", w)
				}
			}

			if strings.Contains(res.stderr, secretValue) {
				t.Errorf("stderr contains the secret value")
			}
		})
	}
}

func TestFailedAssertionWithoutCrashFile(t *testing.T) {
	t.Parallel()

	res := runHelper(t, caseNoCrashFile, false)

	if res.code != assert.ExitCode {
		t.Fatalf("exit code = %d, want %d", res.code, assert.ExitCode)
	}

	if !strings.Contains(res.stderr, `msg="host state is inconsistent"`) {
		t.Errorf("stderr lacks the message")
	}
}

func TestConcurrentFailuresReportOnce(t *testing.T) {
	t.Parallel()

	res := runHelper(t, caseConcurrent, true)

	if res.code != assert.ExitCode {
		t.Fatalf("exit code = %d, want %d", res.code, assert.ExitCode)
	}

	for name, out := range map[string]string{"stderr": res.stderr, "crash file": res.crash} {
		if n := strings.Count(out, "assertion failed: "); n != 1 {
			t.Errorf("%s has %d reports, want 1", name, n)
		}
	}
}

func TestPassingAssertionsReturn(t *testing.T) {
	t.Parallel()

	res := runHelper(t, casePass, true)

	if res.code != exitReturned {
		t.Fatalf("exit code = %d, want %d", res.code, exitReturned)
	}

	if res.stderr != "" || res.crash != "" {
		t.Errorf("stderr = %q, crash file = %q, want both empty", res.stderr, res.crash)
	}
}
