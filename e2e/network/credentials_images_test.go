package network_test

import (
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
)

const (
	credentialHTTP1 = "http1"
	credentialHTTP2 = "http2"
)

//nolint:paralleltest // Matrix boots share the physical accelerator sequentially.
func TestCredentialImageTrust(t *testing.T) {
	for _, image := range []struct{ name, base, protocol string }{
		{"ubuntu", "SBXR_E2E_SYSTEMD", credentialHTTP2},
		{"alpine", "SBXR_E2E_ALPINE", credentialHTTP1},
		{"distroless-nonroot", "", credentialHTTP2},
	} {
		t.Run(image.name, func(t *testing.T) {
			host := fixture.NewVM(t)
			secret := fixture.CredentialSecret(t, host, "image-token")

			ref, closeRegistry := fixture.CredentialImage(t, image.base, false, image.protocol)
			defer closeRegistry()

			fixture.CreateCredentialVM(t, host, ref, secret)
			fixture.RunCredentialCommand(t, host, "vm", "start", "credential")
			initial := fixture.ReadInitialCredentialProbe(t, host)
			fixture.WantCredential(t, initial, image.protocol, "Bearer image-token")
			live := fixture.RunCredentialProbe(t, host, image.protocol)
			fixture.WantCredential(t, live, image.protocol, "Bearer image-token")

			if initial.Root != live.Root {
				t.Fatal("initial workload and live exec have different boot CAs")
			}

			// Stopping PID 1 terminates every process in its PID namespace, including this exec.
			_, err := host.Command(t, "vm", "exec", "credential", "--", "/credential-probe", "stop", initial.PID)

			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 137 {
				t.Fatalf("stop workload exec: %v", err)
			}

			status := fixture.RunCredentialCommand(t, host, "vm", "ls", "--json")
			if !strings.Contains(status, `"workload":"exited"`) {
				t.Fatalf("workload did not exit (status bytes=%d)", len(status))
			}

			after := fixture.RunCredentialProbe(t, host, image.protocol)
			fixture.WantCredential(t, after, image.protocol, "Bearer image-token")

			if initial.Root != after.Root {
				t.Fatal("exec after workload exit changed boot CA")
			}

			fixture.WantCredentialPrivate(t, host, "image-token")
			fixture.RunCredentialCommand(t, host, "vm", "stop", "credential")
			fixture.RunCredentialCommand(t, host, "vm", "cred", "rm", "credential", "httpbingo.org")
			fixture.RunCredentialCommand(t, host, "vm", "start", "credential")

			if image.base == "" {
				output, err := host.Command(
					t,
					"vm",
					"exec",
					"credential",
					"--",
					"/credential-probe",
					"request",
					image.protocol,
				)
				if err == nil || !strings.Contains(output, "certificate signed by unknown authority") {
					t.Fatalf(
						"scratch without rules did not report untrusted public TLS: failed=%t output_bytes=%d",
						err != nil,
						len(output),
					)
				}
			} else {
				plain := fixture.RunCredentialProbe(t, host, image.protocol)
				if plain.Header != "" || plain.Root != "" || plain.Trust {
					t.Fatal("removed rule still intercepts")
				}
			}

			fixture.CheckImageTrustUnchanged(t, host)
			fixture.RunCredentialCommand(t, host, "vm", "stop", "credential")
			fixture.RunCredentialCommand(
				t,
				host,
				"vm",
				"cred",
				"add",
				"credential",
				"--host",
				"httpbingo.org",
				"--secret",
				secret,
			)
			fixture.RunCredentialCommand(t, host, "vm", "start", "credential")
			added := fixture.RunCredentialProbe(t, host, image.protocol)
			fixture.WantCredential(t, added, image.protocol, "Bearer image-token")

			if added.Root == initial.Root {
				t.Fatal("restart retained CA")
			}

			fixture.RunCredentialCommand(t, host, "vm", "stop", "credential")
		})
	}

	t.Run("empty-entrypoint", func(t *testing.T) {
		host := fixture.NewVM(t)
		secret := fixture.CredentialSecret(t, host, "empty-token")

		ref, closeRegistry := fixture.CredentialImage(t, "", true, credentialHTTP1)
		defer closeRegistry()

		fixture.CreateCredentialVM(t, host, ref, secret)
		fixture.RunCredentialCommand(t, host, "vm", "start", "credential")
		fixture.WantCredential(
			t,
			fixture.RunCredentialProbe(t, host, credentialHTTP1),
			credentialHTTP1,
			"Bearer empty-token",
		)
		fixture.RunCredentialCommand(t, host, "vm", "stop", "credential")
	})
}

//nolint:paralleltest // Secret mutations must be ordered with requests on one session.
func TestCredentialSecretRefresh(t *testing.T) {
	host := fixture.NewVM(t)
	secret := fixture.CredentialSecret(t, host, "original-token")

	ref, closeRegistry := fixture.CredentialImage(t, "", true, credentialHTTP2)
	defer closeRegistry()

	fixture.CreateCredentialVM(t, host, ref, secret)
	fixture.RunCredentialCommand(t, host, "vm", "start", "credential")
	session := fixture.NewCredentialSession(t, host)
	first := session.Request(t)
	fixture.WantCredential(t, first, credentialHTTP2, "Bearer original-token")
	fixture.SetCredentialSecret(t, host, secret, "replacement-token")
	next := session.Request(t)
	fixture.WantCredential(t, next, credentialHTTP2, "Bearer replacement-token")

	if !next.Reused || next.Root != first.Root {
		t.Fatal("replacement did not use the same HTTP/2 session")
	}

	fixture.RunCredentialCommand(t, host, "secret", "rm", secret)

	missing := session.Request(t)
	if missing.Status != 502 || missing.Header != "" || !missing.Reused {
		t.Fatal("missing secret did not fail safely on reused HTTP/2 session")
	}

	if missing.ErrorBody != "Bad Gateway\n" {
		t.Fatalf("unexpected 502 body (bytes=%d)", len(missing.ErrorBody))
	}

	for _, secret := range []string{"original-token", "replacement-token"} {
		if strings.Contains(missing.ErrorBody, secret) {
			t.Fatal("502 body disclosed a synthetic secret")
		}

		for name, values := range missing.ResponseHeaders {
			if strings.Contains(strings.ToLower(name), strings.ToLower(secret)) {
				t.Fatal("502 header name disclosed a synthetic secret")
			}

			for _, value := range values {
				if strings.Contains(value, secret) {
					t.Fatal("502 header value disclosed a synthetic secret")
				}
			}
		}
	}

	fixture.WantCredentialPrivate(t, host, "original-token", "replacement-token")
	session.Close(t)
	fixture.RunCredentialCommand(t, host, "vm", "stop", "credential")
}
