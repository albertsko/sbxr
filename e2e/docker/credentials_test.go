package docker_test

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

//nolint:paralleltest // Nested VM and secret lifecycle are deliberately sequential.
func TestNestedCredentialTrust(t *testing.T) {
	host := fixture.NewVM(t)
	secret := fixture.CredentialSecret(t, host, "nested-token")

	ref, closeRegistry := fixture.UpstreamImage(t, "SBXR_E2E_DOCKER", func(config *v1.Config) {
		config.Entrypoint = []string{"dockerd"}
		config.Cmd = []string{
			"--host=unix:///var/run/docker.sock",
			"--storage-driver=vfs",
			"--iptables=false",
			"--ip6tables=false",
			"--bridge=none",
		}
	})
	defer closeRegistry()

	fixture.CreateCredentialVM(t, host, ref, secret)
	fixture.RunCredentialCommand(t, host, "vm", "start", "credential")
	socket := fixture.DockerSocket(host, "credential")
	fixture.WaitDocker(t, host, "credential", socket)
	fixture.RunCredentialDocker(t, socket, fixture.CredentialDockerArchive(t), "load")

	for _, protocol := range []string{"http1", "http2"} {
		t.Run(protocol, func(t *testing.T) {
			output, err := fixture.DockerCommand(
				t,
				socket,
				nil,
				"run",
				"--rm",
				"--network=host",
				"credential-probe",
				"request",
				protocol,
			)
			if err == nil || !strings.Contains(output, "certificate signed by unknown authority") {
				t.Fatalf("nested request without opt-in: failed=%t output_bytes=%d", err != nil, len(output))
			}

			output = fixture.RunCredentialDocker(t, socket, nil, "run", "--rm", "--network=host",
				"-v", "/run/sbxr:/run/sbxr:ro", "-e", "SSL_CERT_FILE=/run/sbxr/ca-bundle.pem",
				"credential-probe", "nested", protocol)

			var result fixture.CredentialResult
			if err := json.Unmarshal([]byte(output), &result); err != nil {
				t.Fatalf("invalid nested probe response (bytes=%d)", len(output))
			}

			fixture.WantCredential(t, result, protocol, "Bearer nested-token")
		})
	}

	fixture.RunCredentialCommand(t, host, "vm", "stop", "credential")
}
