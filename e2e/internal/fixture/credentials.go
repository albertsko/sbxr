package fixture

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// CredentialResult is the static probe's observable TLS and HTTP result.
type CredentialResult struct {
	Protocol, Header, Issuer, Root, PID string
	Status                              int
	ErrorBody                           string
	ResponseHeaders                     map[string][]string
	Reused, Trust                       bool
}

// CredentialSecret owns one unique synthetic Keychain/file item, with cleanup registered before mutation.
func CredentialSecret(t *testing.T, host VM, value string) string {
	t.Helper()

	name := "e2e-" + strings.ToLower(rand.Text())

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		// #nosec G204 -- The executable is the signed fixture binary and arguments are test-owned.
		command := exec.CommandContext(ctx, host.Binary, "secret", "rm", name)

		command.Env = host.Env
		if output, err := command.CombinedOutput(); err != nil {
			t.Errorf("remove owned synthetic secret: %v (output bytes=%d)", err, len(output))
		}
	})
	SetCredentialSecret(t, host, name, value)

	return name
}

// SetCredentialSecret changes a synthetic value through stdin on the public CLI.
func SetCredentialSecret(t *testing.T, host VM, name, value string) {
	t.Helper()
	// #nosec G204 -- The executable is the signed fixture binary and arguments are test-owned.
	command := exec.CommandContext(t.Context(), host.Binary, "secret", "set", name)
	command.Env = host.Env

	command.Stdin = strings.NewReader(value)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("set synthetic secret: %v (output bytes=%d)", err, len(output))
	}
}

// CreateCredentialVM configures the public CLI defaults on an isolated VM.
func CreateCredentialVM(t *testing.T, host VM, ref, secret string) {
	t.Helper()
	RunCredentialCommand(
		t,
		host,
		"vm",
		"create",
		"credential",
		"--image",
		ref,
		"--disk-gib",
		"4",
		"--memory-mib",
		"1024",
	)
	RunCredentialCommand(t, host, "vm", "cred", "add", "credential", "--host", "httpbingo.org", "--secret", secret)
	host.StopOnCleanup(t, "credential")
}

// RunCredentialProbe makes one verified HTTPS request using the workload's effective environment.
func RunCredentialProbe(t *testing.T, host VM, protocol string) CredentialResult {
	t.Helper()

	return decodeCredential(
		t,
		RunCredentialCommand(t, host, "vm", "exec", "credential", "--", "/credential-probe", "request", protocol),
	)
}

func decodeCredential(t *testing.T, output string) CredentialResult {
	t.Helper()

	var result CredentialResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("invalid credential probe response (bytes=%d)", len(output))
	}

	return result
}

// ReadInitialCredentialProbe waits on a Unix socket served after the initial workload's request.
func ReadInitialCredentialProbe(t *testing.T, host VM) CredentialResult {
	t.Helper()

	return decodeCredential(
		t,
		RunCredentialCommand(t, host, "vm", "exec", "credential", "--", "/credential-probe", "initial-result"),
	)
}

// WantCredential checks exact injection, protocol and verified boot trust without printing the secret.
func WantCredential(t *testing.T, result CredentialResult, protocol, header string) {
	t.Helper()

	want := "HTTP/1.1"
	if protocol == "http2" {
		want = "HTTP/2.0"
	}

	if result.Protocol != want || result.Status != 200 {
		t.Fatalf(
			"credential protocol/status mismatch: protocol_match=%t status=%d",
			result.Protocol == want,
			result.Status,
		)
	}

	if result.Header != header {
		t.Fatalf("credential mismatch: got_bytes=%d want_bytes=%d", len(result.Header), len(header))
	}

	if result.Root == "" || result.Issuer != "sbxr boot CA" || !result.Trust {
		t.Fatal("request did not verify against this boot's read-only CA")
	}
}

// WantCredentialPrivate checks persisted configuration, console and guest environment for synthetic values.
func WantCredentialPrivate(t *testing.T, host VM, values ...string) {
	t.Helper()

	var environment strings.Builder
	environment.WriteString(
		RunCredentialCommand(t, host, "vm", "exec", "credential", "--", "/credential-probe", "environment"),
	)

	for _, path := range []string{"vm.json", "console.log"} {
		data, err := os.ReadFile(filepath.Join(host.State, "vms", "credential", path))
		if err != nil {
			t.Fatal(err)
		}

		environment.Write(data)
	}

	for _, value := range values {
		if strings.Contains(environment.String(), value) {
			t.Fatal("synthetic secret leaked into VM configuration, console or environment")
		}
	}
}

// CheckImageTrustUnchanged checks original CA paths on a subsequent boot with no credential rules.
func CheckImageTrustUnchanged(t *testing.T, host VM) {
	t.Helper()
	RunCredentialCommand(t, host, "vm", "exec", "credential", "--", "/credential-probe", "unchanged")
}

// CredentialSession keeps one guest transport alive across host secret mutations.
type CredentialSession struct {
	command *exec.Cmd
	input   io.WriteCloser
	output  *bufio.Scanner
}

// NewCredentialSession starts a line-oriented HTTP/2 probe through the real exec stream.
func NewCredentialSession(t *testing.T, host VM) *CredentialSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	t.Cleanup(cancel)

	// #nosec G204 -- The executable is the signed fixture binary and arguments are test-owned.
	command := exec.CommandContext(
		ctx,
		host.Binary,
		"vm",
		"exec",
		"credential",
		"--",
		"/credential-probe",
		"session",
		"http2",
	)
	command.Env = host.Env

	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = input.Close()

		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	})

	return &CredentialSession{command: command, input: input, output: bufio.NewScanner(output)}
}

// Request waits for one response before the caller changes the host secret.
func (session *CredentialSession) Request(t *testing.T) CredentialResult {
	t.Helper()

	if _, err := fmt.Fprintln(session.input, "request"); err != nil {
		t.Fatal(err)
	}

	if !session.output.Scan() {
		t.Fatalf("probe session ended: %v", session.output.Err())
	}

	return decodeCredential(t, session.output.Text())
}

// Close ends the guest process and checks its exit status.
func (session *CredentialSession) Close(t *testing.T) {
	t.Helper()

	if err := session.input.Close(); err != nil {
		t.Fatal(err)
	}

	if err := session.command.Wait(); err != nil {
		t.Fatal(err)
	}
}

// RunCredentialCommand captures probe output without exposing it in failure diagnostics.
func RunCredentialCommand(t *testing.T, host VM, args ...string) string {
	t.Helper()

	output, err := host.Command(t, args...)
	if err != nil {
		t.Fatalf("credential command failed: %v (output bytes=%d)", err, len(output))
	}

	return output
}

// RunCredentialDocker captures nested probe output without exposing it in failure diagnostics.
func RunCredentialDocker(t *testing.T, socket string, input []byte, args ...string) string {
	t.Helper()

	output, err := DockerCommand(t, socket, input, args...)
	if err != nil {
		t.Fatalf("credential Docker command failed: %v (output bytes=%d)", err, len(output))
	}

	return output
}
