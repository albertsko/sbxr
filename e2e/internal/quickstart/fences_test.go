package quickstart

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const processTestToken = "unique-test-token"

func document(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile("../../../docs/quickstart.md")
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestExactBodies(t *testing.T) {
	t.Parallel()
	doc := document(t)

	steps, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		"b508c5589f28cab9ecd05e039b3fdefe5800776fc522e26e62783354f1cb62c5",
		"0d756792a442cf346785fb7d6502e5d7d318e5ece94deb20c3fe3f6ab8bb009b",
		"e9ca5f0c50a967366e00a6ce727045ef6d5242fbf53c68f3da2682b787b4065f",
		"9e1fcca5ebf34cbd2b5a05d3000150518965188ec084d20986c405fd00ec4ab9",
		"8b29124379b890c37c868468b08c5db4f8317286991a62e4bdff743e01c73b5c",
		"a6561f4530885a47bf61354a2cb614537f1ed96e4d2da89a2f464d0eb32552bf",
		"ef6af4dc96dfbc8f1c0096d8cdc04d04c83f8f63b5cf71f89b4e0153684c9d2f",
		"37f8610f1f9b46a204b3bc369d89755821b7a146a22d5fd81a154c1ce74e460f",
		"5b158f53c48439ef73953d52830e2638460da59f800df92eefb0b0dafd11fd1d",
		"fba739f0008bb45c4640fe38b49c9e3bd89a7ac8ae0110e19ef145c5aaa25f69",
		"0b8d652e2167cc94c58090c0089e2f6d4aa8b6aac0cba580c43791558b527df9",
		"a2dfd26644c5df81476a933f6773064a9701aba19d99ed108a90770778a226d9",
		"5b158f53c48439ef73953d52830e2638460da59f800df92eefb0b0dafd11fd1d",
		"bc0384edf6bf2933f49e1407ff943412c35e6839e9fedafbdbb1ac993460b57e",
		"cd471e190cba2c8cd02c732dbe30e68955d3c613c5c8c48963d35cef3f449bac",
		"07b4c4bc36f6f61d66d3db2c0f5f88b93ec0799649eab7db6edb9bb69c06a237",
	}
	if len(steps) != len(want) {
		t.Fatalf("got %d steps, want %d", len(steps), len(want))
	}

	for i, step := range steps {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(step.Body))); got != want[i] {
			t.Errorf("%s body hash = %s, want %s", step.Name, got, want[i])
		}

		if !strings.Contains(doc, "```sh\n"+step.Body+"```") {
			t.Errorf("%s body changed", step.Name)
		}
	}

	if !strings.Contains(steps[4].Body, "eval \"$(sbxr env dev)\"\ndocker context show\ndocker run") {
		t.Error("environment commands changed")
	}

	if !strings.Contains(steps[13].Body, "--template 'Bearer {secret}'") ||
		strings.Contains(steps[13].Body, "{{secret}}") {
		t.Error("credential template changed")
	}

	if steps[8].Body != steps[12].Body ||
		!strings.Contains(steps[12].Body, `--cacert "${CURL_CA:-/run/sbxr/ca-bundle.pem}"`) ||
		strings.Contains(doc, "/dev/stdin") {
		t.Error("retry is not the same verified request")
	}
}

//nolint:goconst // Literal expected errors identify each isolated rejection.
func TestInvalidSelection(t *testing.T) {
	t.Parallel()
	doc := document(t)

	marker := "<!-- quickstart: init foreground -->"
	wantErrors := map[string]string{
		"empty":              "required steps missing or out of order",
		"missing":            "unclassified or empty fence",
		"duplicate_metadata": "invalid or duplicate fence metadata",
		"wrong_mode":         "unexpected classification:",
		"unclassified":       "unclassified or empty fence",
		"empty_body":         "unclassified or empty fence",
		"malformed":          "invalid or duplicate fence metadata",
		"intervening_text":   "metadata must immediately precede a fence",
		"unterminated":       "unterminated fence",
		"pending":            "required steps missing or out of order",
		"duplicate_step":     "unexpected classification:",
		"wrong_fence":        "unclassified or empty fence",
		"traversal_name":     "invalid or duplicate fence metadata",
		"out_of_order":       "unexpected classification:",
	}

	for name, input := range map[string]string{
		"empty":              "",
		"missing":            strings.Replace(doc, marker, "", 1),
		"duplicate_metadata": strings.Replace(doc, marker, marker+"\n"+marker, 1),
		"wrong_mode":         strings.Replace(doc, marker, "<!-- quickstart: init alternative -->", 1),
		"unclassified":       doc + "\n```sh\ntrue\n```\n",
		"empty_body":         strings.Replace(doc, "sbxr init --yes\n", "", 1),
		"malformed":          strings.Replace(doc, marker, "<!-- quickstart: init -->", 1),
		"intervening_text":   strings.Replace(doc, marker, marker+"\nprose", 1),
		"unterminated":       doc + "\n```text\ntext",
		"pending":            doc + "\n" + marker,
		"duplicate_step":     doc + "\n" + marker + "\n```sh\ntrue\n```\n",
		"wrong_fence":        strings.Replace(doc, "```sh", "```bash", 1),
		"traversal_name":     strings.Replace(doc, marker, "<!-- quickstart: ../init foreground -->", 1),
		"out_of_order": strings.Replace(strings.Replace(doc, marker,
			"<!-- quickstart: doctor foreground -->", 1),
			"<!-- quickstart: doctor foreground -->\n```sh\nsbxr doctor",
			"<!-- quickstart: init foreground -->\n```sh\nsbxr doctor", 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := Parse([]byte(input)); err == nil || !strings.HasPrefix(err.Error(), wantErrors[name]) {
				t.Fatalf("error = %v, want %q", err, wantErrors[name])
			}
		})
	}
}

//nolint:goconst // Literal Python parity records are independently readable.
func TestDenialSummary(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		record map[string]any
		want   string
	}{
		{
			map[string]any{
				"id": 1, "name": domain + ".", "reason": "default_deny", "name_source": "dns",
				"dst": "10.0.0.1:443",
			},
			"denied: id=1 name=domain reason=default_deny name_source=dns has_dst=True",
		},
		{
			map[string]any{"id": 2, "name": domain + ".localdomain", "reason": "default_deny", "name_source": "dns"},
			"denied: id=2 name=domain+suffix reason=default_deny name_source=dns has_dst=False",
		},
		{
			map[string]any{
				"id": 3, "name": "private.example", "reason": "default_deny", "name_source": "dns",
				"dst": "192.0.2.7:443", "token": "do-not-copy",
			},
			"denied: id=3 name=other-name reason=default_deny name_source=dns has_dst=True",
		},
		{map[string]any{"id": 4}, "denied: id=4 name=no-name reason=None name_source=None has_dst=False"},
	} {
		if got := denialSummary(test.record); got != test.want {
			t.Errorf("got %q, want %q", got, test.want)
		}
	}
}

func TestLaunchdReadiness(t *testing.T) {
	t.Parallel()
	t.Run("scheduled_then_running", func(t *testing.T) {
		t.Parallel()

		calls := 0

		err := waitLaunchd(t.Context(), func() (result, error) {
			calls++

			state := "spawn scheduled"
			if calls > 1 {
				state = "running"
			}

			return result{stdout: "program = /fixture/sbxr\nstate = " + state + "\n"}, nil
		}, "/fixture/sbxr", time.Second)
		if err != nil || calls != 2 {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	})
	t.Run("wrong_binary", func(t *testing.T) {
		t.Parallel()

		err := waitLaunchd(t.Context(), func() (result, error) {
			return result{stdout: "program = /other/sbxr\nstate = running\n"}, nil
		}, "/fixture/sbxr", time.Second)
		if err == nil || !strings.Contains(err.Error(), "unexpected daemon executable") {
			t.Fatal(err)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		t.Parallel()

		err := waitLaunchd(t.Context(), func() (result, error) {
			return result{stdout: "program = /fixture/sbxr\nstate = waiting\n"}, nil
		}, "/fixture/sbxr", 0)
		if err == nil || !strings.Contains(err.Error(), "deadline") {
			t.Fatal(err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		if err := waitLaunchd(ctx, func() (result, error) { return result{}, nil },
			"/fixture/sbxr", time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context cancellation", err)
		}
	})
}

func TestOnlyManagerSocketIsShared(t *testing.T) {
	t.Parallel()

	tmp := shortTempDir(t)

	native, private := filepath.Join(tmp, "n"), filepath.Join(tmp, "r")
	for _, path := range []string{filepath.Join(native, "systemd"), private} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	socket := filepath.Join(native, "systemd", "private")

	listenUnix(t, socket)

	link, err := linkSystemdSocket(private, native)
	if err != nil {
		t.Fatal(err)
	}

	expectedLink := filepath.Join(private, "systemd", "private")
	if link != expectedLink {
		t.Fatalf("cleanup path = %q, want %q", link, expectedLink)
	}

	client, err := (&net.Dialer{}).DialContext(t.Context(), "unix", expectedLink)
	if err != nil {
		t.Fatal(err)
	}

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(filepath.Join(private, "sbxr"), 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(native, "sbxr")); !os.IsNotExist(err) {
		t.Fatalf("shared private runtime: %v", err)
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode()&os.ModeSocket == 0 {
		t.Fatal("manager socket removed")
	}
}

//nolint:goconst // Independent literal secret-leak cases.
func TestCommandEvidence(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, script, secret, want string
		check, fails               bool
	}{
		{"success", "printf hello; printf warning >&2", "secret", "sh: exit=0 stdout_bytes=5 stderr_bytes=7", true, false},
		{"unchecked_exit", "exit 7", "secret", "sh: exit=7 stdout_bytes=0 stderr_bytes=0", false, false},
		{"checked_exit", "exit 7", "secret", "sh: exit=7 stdout_bytes=0 stderr_bytes=0", true, true},
		{"stdout_secret", "printf secret", "secret", "sh: exit=0 stdout_bytes=6 stderr_bytes=0", false, true},
		{"stderr_secret", "printf secret >&2", "secret", "sh: exit=0 stdout_bytes=0 stderr_bytes=6", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			r := runner{vars: map[string]string{"PATH": "/usr/bin:/bin"}, token: test.secret}

			_, err := r.command(t.Context(), test.check, "sh", "-c", test.script)
			if (err != nil) != test.fails {
				t.Fatalf("error = %v", err)
			}

			if len(r.transcript) != 1 || r.transcript[0] != test.want {
				t.Fatalf("evidence = %q, want %q", r.transcript, test.want)
			}
		})
	}
}

func TestRunRejectsRelativePrefix(t *testing.T) {
	t.Parallel()

	if err := Run(t.Context(), nil, Env{Prefix: "../escape"}); err == nil ||
		err.Error() != "quickstart prefix must be absolute" {
		t.Fatalf("error = %v, want absolute prefix rejection", err)
	}
}

func TestFailureEvidence(t *testing.T) {
	t.Parallel()
	r := stateFixture(t, "private\nsecret\n")
	r.transcript = []string{"step=preview"}

	if err := r.summarizeLogs(); err != nil {
		t.Fatal(err)
	}

	if err := r.saveEvidence(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(r.env.ArtifactDir, fmt.Sprintf("failure-%d.log", os.Getpid())))
	if err != nil {
		t.Fatal(err)
	}

	want := "step=preview\naudit.log: bytes=15 lines=2 synthetic_secret_present=True\n"
	if string(data) != want {
		t.Fatalf("evidence = %q, want %q", data, want)
	}
}

func TestCommandUsesPrivatePath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	path := filepath.Join(dir, "quickstart-private-command")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf private"), 0o700); err != nil {
		t.Fatal(err)
	}

	r := runner{vars: map[string]string{"PATH": dir}, token: "secret"}

	out, err := r.command(t.Context(), true, "quickstart-private-command")
	if err != nil {
		t.Fatal(err)
	}

	if out.stdout != "private" {
		t.Fatalf("output = %q", out.stdout)
	}
}

func TestCommandNormalizesNewlines(t *testing.T) {
	t.Parallel()

	r := runner{vars: map[string]string{"PATH": "/usr/bin:/bin"}, token: "secret"}

	out, err := r.command(t.Context(), true, "sh", "-c", `printf 'a\r\nb\rc\n'`)
	if err != nil {
		t.Fatal(err)
	}

	if out.stdout != "a\nb\nc\n" {
		t.Fatalf("output = %q", out.stdout)
	}

	if r.transcript[0] != "sh: exit=0 stdout_bytes=6 stderr_bytes=0" {
		t.Fatal(r.transcript)
	}
}

func TestLogLineCounts(t *testing.T) {
	t.Parallel()

	for name, data := range map[string]string{"crlf": "a\r\nb\r\n", "cr": "a\rb\r", "lf": "a\nb\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := stateFixture(t, data)
			if err := r.summarizeLogs(); err != nil {
				t.Fatal(err)
			}

			want := fmt.Sprintf("audit.log: bytes=%d lines=2 synthetic_secret_present=False", len(data))
			if r.transcript[0] != want {
				t.Fatalf("got %q, want %q", r.transcript, want)
			}
		})
	}
}

//nolint:goconst // Each case states its documented command and isolated invalid field.
func TestPolicyChecks(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, step, stdout string
		code               int
		fails              bool
	}{
		{"denied_request", stepDeny, "", 7, false},
		{"unexpected_success", stepDeny, "", 0, true},
		{"docker_cli_error", stepDeny, "", 125, true},
		{"terminated", stepDeny, "", -1, true},
		{"retry", "retry", "sbxr-e2e-https-ok\n", 0, false},
		{"wrong_retry", "retry", "other", 0, true},
		{
			"exact_denial", "denied",
			`[{"host":"dev","name":"https.e2e.sbxr.test.","reason":"default_deny","name_source":"dns"}]`, 0, false,
		},
		{
			"wrong_host", "denied",
			`[{"host":"other","name":"https.e2e.sbxr.test","reason":"default_deny","name_source":"dns"}]`, 0, true,
		},
		{
			"suffix", "denied",
			`[{"host":"dev","name":"https.e2e.sbxr.test.localdomain","reason":"default_deny","name_source":"dns"}]`, 0, true,
		},
		{
			"wrong_reason", "denied",
			`[{"host":"dev","name":"https.e2e.sbxr.test","reason":"other","name_source":"dns"}]`, 0, true,
		},
		{
			"wrong_source", "denied",
			`[{"host":"dev","name":"https.e2e.sbxr.test","reason":"default_deny","name_source":"other"}]`, 0, true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			r := runner{}

			err := r.checkStep(t.Context(), test.step, result{stdout: test.stdout, code: test.code})
			if (err != nil) != test.fails {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func shortTempDir(t *testing.T) string {
	t.Helper()

	tmp, err := os.MkdirTemp("", "qs-") //nolint:usetesting // macOS Unix socket paths have a 104-byte limit.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(tmp); err != nil {
			t.Error(err)
		}
	})

	return tmp
}

func TestRecordsRejectTrailingJSON(t *testing.T) {
	t.Parallel()

	for _, input := range []string{"[] garbage", "[] {}"} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()

			if _, err := records(input); err == nil {
				t.Fatalf("accepted %q", input)
			}
		})
	}
}

func TestCleanupRejectsSocketSymlink(t *testing.T) {
	t.Parallel()

	dir := shortTempDir(t)
	for _, name := range []string{"h", "r"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	socket := filepath.Join(dir, "socket")

	listenUnix(t, socket)

	link := filepath.Join(dir, "r", "link")
	if err := os.Symlink(socket, link); err != nil {
		t.Fatal(err)
	}

	port, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	_, portNumber, err := net.SplitHostPort(port.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	if err := port.Close(); err != nil {
		t.Fatal(err)
	}

	r := runner{
		env: Env{Prefix: dir}, vars: map[string]string{"PATH": "/usr/bin:/bin"},
		token: "quickstart-test-unique-token-09162", port: portNumber,
	}

	err = r.checkCleanup(t.Context())
	if err == nil || !strings.Contains(err.Error(), "private runtime socket survived cleanup") {
		t.Fatalf("socket symlink was not detected: %v", err)
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	if err := r.checkCleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestMarkdownNewlineParity(t *testing.T) {
	t.Parallel()
	doc := document(t)

	want, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}

	for name, newline := range map[string]string{"LF": "\n", "CRLF": "\r\n", "CR": "\r"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := Parse([]byte(strings.ReplaceAll(doc, "\n", newline)))
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(got, want) {
				t.Fatal("script bytes changed with file newlines")
			}
		})
	}
}

func listenUnix(t *testing.T, path string) {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
}

func stateFixture(t *testing.T, data string) runner {
	t.Helper()
	dir := t.TempDir()

	state := filepath.Join(dir, "s")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(state, "audit.log"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	return runner{env: Env{Prefix: dir, ArtifactDir: filepath.Join(dir, "artifacts")}, token: "secret"}
}

func TestManagerRuntimeRequiresAbsolutePath(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"", "relative", "../escape"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			if err := validateManagerRuntime(path); err == nil ||
				err.Error() != "XDG_RUNTIME_DIR must be absolute and non-empty" {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestLinuxRunRejectsManagerRuntimeBeforeSetup(t *testing.T) {
	if runtime.GOOS != linux {
		t.Skip("Linux manager preflight")
	}

	for _, path := range []string{"", "relative"} {
		t.Run(path, func(t *testing.T) {
			t.Setenv("XDG_RUNTIME_DIR", path)
			prefix := t.TempDir()

			err := Run(t.Context(), nil, Env{Prefix: prefix})
			if err == nil || err.Error() != "XDG_RUNTIME_DIR must be absolute and non-empty" {
				t.Fatalf("error = %v", err)
			}

			entries, err := os.ReadDir(prefix)
			if err != nil {
				t.Fatal(err)
			}

			if len(entries) != 0 {
				t.Fatal("runtime validation wrote private files")
			}
		})
	}
}

func TestForegroundWaitsForOutputEOF(t *testing.T) {
	t.Parallel()

	r := runner{vars: map[string]string{"PATH": "/usr/bin:/bin"}, token: processTestToken}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	out, err := r.command(ctx, true, "sh", "-c", "(sleep 1.2; printf complete) & exit 0")
	if err != nil {
		t.Fatal(err)
	}

	if out.stdout != "complete" {
		t.Fatalf("output = %q", out.stdout)
	}
}

func TestForegroundKillsDescendant(t *testing.T) {
	t.Parallel()

	for _, holdPipe := range []bool{false, true} {
		t.Run(strconv.FormatBool(holdPipe), func(t *testing.T) {
			t.Parallel()

			r := runner{vars: map[string]string{"PATH": "/usr/bin:/bin"}, token: processTestToken}

			body := "sleep 30 >/dev/null 2>&1 & echo $!; exit 0"
			if holdPipe {
				body = "sleep 30 & echo $!; exit 0"
			}

			ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
			defer cancel()

			out, err := r.command(ctx, true, "sh", "-c", body)

			pid, parseErr := strconv.Atoi(strings.TrimSpace(out.stdout))
			if parseErr != nil {
				t.Fatalf("child PID: %q: %v", out.stdout, parseErr)
			}

			gone := false

			t.Cleanup(func() {
				if gone {
					return
				}

				if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					t.Error(err)
				}
			})

			if holdPipe && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("error = %v, want deadline", err)
			}

			if !holdPipe && err != nil {
				t.Error(err)
			}

			deadline := time.Now().Add(2 * time.Second)
			for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				if time.Now().After(deadline) {
					t.Fatal("descendant survived command")
				}

				if err := pause(t.Context(), 10*time.Millisecond); err != nil {
					t.Fatal(err)
				}
			}

			gone = true
		})
	}
}

func TestSignalAndDeadlineEvidence(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, script, want string
		deadline           bool
	}{
		{"signal", "kill -TERM $$", "step=probe\nsh: exit=-15 stdout_bytes=0 stderr_bytes=0\n", false},
		{"deadline", "printf partial; sleep 30", "step=probe\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := runner{
				env: Env{ArtifactDir: t.TempDir()}, vars: map[string]string{"PATH": "/usr/bin:/bin"},
				token: processTestToken, transcript: []string{"step=probe"},
			}
			ctx := t.Context()

			if test.deadline {
				var cancel context.CancelFunc

				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
			}

			_, err := r.command(ctx, false, "sh", "-c", test.script)
			if test.deadline && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error = %v", err)
			}

			if !test.deadline && err != nil {
				t.Fatal(err)
			}

			if err := r.saveEvidence(); err != nil {
				t.Fatal(err)
			}

			data, err := os.ReadFile(filepath.Join(r.env.ArtifactDir, fmt.Sprintf("failure-%d.log", os.Getpid())))
			if err != nil {
				t.Fatal(err)
			}

			if string(data) != test.want {
				t.Fatalf("got %q, want %q", data, test.want)
			}
		})
	}
}

func TestReapedBackgroundIsNeverSignaled(t *testing.T) {
	t.Parallel()

	r := runner{vars: map[string]string{"PATH": "/usr/bin:/bin"}}

	child, err := r.startBackground("exit 0")
	if err != nil {
		t.Fatal(err)
	}

	if child == nil {
		t.Fatal("background process not started")
	}

	deadline := time.Now().Add(time.Second)

	for {
		done, err := child.poll()
		if err != nil {
			t.Fatal(err)
		}

		if done {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("background process was not reaped")
		}

		if err := pause(t.Context(), time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}

	child.process = nil // Any attempted signal after reaping must fail instead of using a stale group ID.

	r.nginx = child
	if err := r.terminateNginx(t.Context()); err != nil {
		t.Fatal(err)
	}

	if r.nginx != nil {
		t.Fatal("cleanup retained the reaped process")
	}
}
