package network_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/vm"
)

//nolint:paralleltest // Boots are sequential to compare fresh per-boot trust.
func TestGuestCredentialBoot(t *testing.T) {
	host := fixture.NewVM(t)

	ref, shutdown := fixture.WorkloadImage(t)
	defer shutdown()

	value := make([]byte, 24)
	if _, err := rand.Read(value); err != nil {
		t.Fatal(err)
	}

	token := hex.EncodeToString(value)
	secretName := "e2e-" + strings.ToLower(rand.Text())
	command := exec.CommandContext(t.Context(), host.Binary, "secret", "set", secretName)
	command.Env = host.Env

	command.Stdin = strings.NewReader(token)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("store synthetic test secret: %v (output bytes=%d)", err, len(output))
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		command := exec.CommandContext(ctx, host.Binary, "secret", "rm", secretName)

		command.Env = host.Env
		if output, err := command.CombinedOutput(); err != nil {
			t.Errorf("remove synthetic secret: %v (output bytes=%d)", err, len(output))
		}
	})
	fixture.RunCredentialCommand(
		t,
		host,
		"vm",
		"create",
		"credential",
		"--image",
		ref,
		"--disk-gib",
		"1",
		"--memory-mib",
		"256",
	)
	editVMConfig(t, host, "credential", func(cfg *vm.Config) {
		cfg.Credentials = []vm.Credential{
			{Host: "httpbingo.org", Secret: secretName, Header: "X-Sbxr-Test-Token", Template: "{secret}"},
		}
	})
	host.StopOnCleanup(t, "credential")
	fixture.RunCredentialCommand(t, host, "vm", "start", "credential")

	first := ""

	for _, protocol := range []string{"http1", "http2"} {
		t.Run(protocol, func(t *testing.T) {
			result := credentialProbe(t, host, "credential", protocol, "intercepted")
			if result.Header != token {
				t.Fatal("echo did not contain the exact synthetic token")
			}

			if result.Issuer != "sbxr boot CA" || !result.Trust || result.Root == "" {
				t.Fatal("guest boot trust mismatch")
			}

			if first != "" && first != result.Root {
				t.Fatal("CA changed within one boot")
			}

			first = result.Root
		})
	}

	fixture.RunCredentialCommand(t, host, "vm", "stop", "credential")
	fixture.RunCredentialCommand(t, host, "vm", "start", "credential")

	next := credentialProbe(t, host, "credential", "http1", "intercepted")
	if next.Root == first || next.Root == "" {
		t.Fatal("stop/start did not rotate public CA")
	}

	if next.Header != token {
		t.Fatal("second boot did not inject token")
	}

	fixture.RunCredentialCommand(t, host, "vm", "stop", "credential")
	fixture.RunCredentialCommand(
		t,
		host,
		"vm",
		"create",
		"raw",
		"--image",
		ref,
		"--disk-gib",
		"1",
		"--memory-mib",
		"256",
	)
	host.StopOnCleanup(t, "raw")
	fixture.RunCredentialCommand(t, host, "vm", "start", "raw")

	raw := credentialProbe(t, host, "raw", "http2", "raw")
	if raw.Header != "" || raw.Issuer == "sbxr boot CA" || raw.Root != "" {
		t.Fatalf("raw control mismatch: header_bytes=%d root_present=%t", len(raw.Header), raw.Root != "")
	}

	fixture.RunCredentialCommand(t, host, "vm", "stop", "raw")
}

type credentialProbeResult struct {
	Protocol string
	Header   string
	Issuer   string
	Root     string
	Trust    bool
}

func credentialProbe(t *testing.T, host fixture.VM, name, protocol, mode string) credentialProbeResult {
	t.Helper()
	output := fixture.RunCredentialCommand(t, host, "vm", "exec", name, "--", "/workload", "https", protocol, mode)

	var result credentialProbeResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("invalid HTTPS probe response (bytes=%d)", len(output))
	}

	want := map[string]string{"http1": "HTTP/1.1", "http2": "HTTP/2.0"}[protocol]
	if result.Protocol != want {
		t.Fatalf("HTTPS protocol mismatch: got_bytes=%d want_bytes=%d", len(result.Protocol), len(want))
	}

	return result
}
