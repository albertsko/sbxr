package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/api"
)

func TestHostStatusGolden(t *testing.T) {
	t.Parallel()

	host := api.Host{
		Idle: api.IdleStatus{
			Phase:    "busy",
			Reason:   "none",
			Activity: []api.Activity{{Kind: "containers", Count: 2}},
		},
		Name:         testHostName,
		State:        api.HostStateRunning,
		ConfigStatus: api.ConfigStatusPendingRestart,
		ConfigError:  "",
		Failure:      "",
		CA: api.CAStatus{
			ActiveStore:         testCredentialFile,
			DesiredStore:        testCredentialKeychain,
			Generation:          3,
			PublishedGeneration: 2,
			Fingerprint:         "SHA256:0123456789ABCDEF",
			Phase:               "pending_publication",
			Reason:              "pending_publication",
			Fix:                 "start the host VM and wait for container trust publication",
		},
		PublishedPorts: []api.PublishedPort{{
			Protocol:      testProtocolTCP,
			HostPort:      8080,
			ContainerPort: 80,
			ContainerID:   "0123456789ab",
			IPv6:          true,
		}},
		Processes: []api.VMProcess{{
			Name:                "vm",
			PID:                 4321,
			ResidentMemoryBytes: 128 * 1024 * 1024,
		}},
	}
	result := api.HostStatusResult{Host: host}

	tests := []struct {
		name   string
		json   bool
		golden string
	}{
		{name: "human", json: false, golden: "host-status.golden"},
		{name: "JSON", json: true, golden: "host-status-json.golden"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var output bytes.Buffer

			deps := &commandDeps{
				input:       bytes.NewReader(nil),
				output:      &output,
				errorOutput: &bytes.Buffer{},
				environ:     []string{testTermDumb, "NO_COLOR=1"},
				dirs:        nil,
				client:      nil,
				installer:   nil,
			}
			flags := &globalFlags{json: testCase.json, yes: false}

			if err := renderHostResult(deps, flags, result, host); err != nil {
				t.Fatal(err)
			}

			assertGolden(t, testCase.golden, output.Bytes())
		})
	}
}

func assertGolden(t *testing.T, name string, got []byte) {
	t.Helper()

	path := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, want) {
		t.Errorf("%s mismatch\n--- got ---\n%s--- want ---\n%s", name, got, want)
	}
}
