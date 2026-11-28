package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHasHypervisorEntitlement(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data string
		want bool
	}{
		{
			name: "enabled",
			data: `<plist><dict><key>com.apple.security.hypervisor</key><true/></dict></plist>`,
			want: true,
		},
		{
			name: "enabled with spaced element",
			data: `<plist><dict><key>com.apple.security.hypervisor</key><true /></dict></plist>`,
			want: true,
		},
		{
			name: "disabled",
			data: `<plist><dict><key>com.apple.security.hypervisor</key><false/></dict></plist>`,
			want: false,
		},
		{name: "missing", data: `<plist><dict/></plist>`, want: false},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := hasHypervisorEntitlement([]byte(testCase.data)); got != testCase.want {
				t.Errorf("hasHypervisorEntitlement() = %t, want %t", got, testCase.want)
			}
		})
	}
}

func TestDockerContextConflicts(t *testing.T) {
	t.Parallel()

	runtimeDir := t.TempDir()
	contexts := []dockerContextMetadata{
		{
			Name: "sbxr-dev",
			Endpoints: map[string]dockerContextEndpoint{
				"docker": {
					Host: "unix://" + filepath.Join(runtimeDir, "hosts", "dev", "docker.sock"),
				},
			},
		},
		{
			Name: "sbxr-other",
			Endpoints: map[string]dockerContextEndpoint{
				"docker": {Host: "unix:///different/docker.sock"},
			},
		},
	}

	conflicts := dockerContextConflicts(runtimeDir, "sbxr-missing", contexts)
	if len(conflicts) != 2 {
		t.Fatalf("dockerContextConflicts() = %v, want 2 conflicts", conflicts)
	}
}

func TestCheckDockerContextsReadsCLIConfig(t *testing.T) {
	t.Parallel()

	dockerDir := t.TempDir()

	metaDir := filepath.Join(dockerDir, "contexts", "meta", "hash")
	if err := os.MkdirAll(metaDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(dockerDir, "config.json"),
		[]byte(`{"currentContext":"sbxr-dev"}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	runtimeDir := t.TempDir()

	metadata := `{
  "Name": "sbxr-dev",
  "Endpoints": {
    "docker": {
      "Host": "unix://` + filepath.Join(runtimeDir, "hosts", "dev", "docker.sock") + `"
    }
  }
}`
	if err := os.WriteFile(filepath.Join(metaDir, "meta.json"), []byte(metadata), 0o600); err != nil {
		t.Fatal(err)
	}

	check := checkDockerContexts(runtimeDir, []string{"DOCKER_CONFIG=" + dockerDir})
	if check.Status != CheckPass {
		t.Errorf("checkDockerContexts() = %+v, want pass", check)
	}
}
