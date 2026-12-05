package dockerctx

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	testContextName   = "sbxr-dev"
	testContextHost   = "unix:///private/tmp/sbxr/docker.sock"
	validationHostURL = "unix:///tmp/docker.sock"
)

func TestContextPathUsesDockerNameHash(t *testing.T) {
	t.Parallel()

	const expectedID = "67c0b3d2be59dd487e64beb333ba591a7c9d0d4b4302eb8dddf78adacc7e3d1d"

	if got := contextID(testContextName); got != expectedID {
		t.Fatalf("contextID() = %q, want %q", got, expectedID)
	}

	root := filepath.Join(string(filepath.Separator), "docker")

	want := filepath.Join(root, "contexts", "meta", expectedID, "meta.json")
	if got := metadataPath(root, testContextName); got != want {
		t.Fatalf("metadataPath() = %q, want %q", got, want)
	}
}

func TestCreateAndRemoveContext(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "config.json")

	configData := []byte(`{"currentContext":"neighbor","detachKeys":"ctrl-@"}`)
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}

	options := Options{
		DockerConfigDir: configDir,
		Name:            testContextName,
		Host:            testContextHost,
	}

	if err := Create(t.Context(), options); err != nil {
		t.Fatal(err)
	}

	path := metadataPath(configDir, options.Name)

	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var metadata metadataFile
	if err := json.Unmarshal(written, &metadata); err != nil {
		t.Fatal(err)
	}

	if metadata.Name != options.Name {
		t.Errorf("metadata name = %q, want %q", metadata.Name, options.Name)
	}

	if !ownedBySBXR(metadata) {
		t.Errorf("metadata owner = %#v, want sbxr marker", metadata.Metadata)
	}

	if metadata.Metadata["Description"] != contextDescription {
		t.Errorf("metadata description = %#v, want %q", metadata.Metadata["Description"], contextDescription)
	}

	endpoint, ok := metadata.Endpoints[dockerEndpointName]
	if !ok {
		t.Fatal("metadata has no Docker endpoint")
	}

	if endpoint.Host != options.Host || endpoint.SkipTLSVerify {
		t.Errorf("Docker endpoint = %#v, want host %q without TLS verification", endpoint, options.Host)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("metadata mode = %04o, want 0600", got)
	}

	contextDirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}

	if got := contextDirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("context directory mode = %04o, want 0700", got)
	}

	originalIdentity := fileIdentity(t, path)
	if err := Create(t.Context(), options); err != nil {
		t.Fatal(err)
	}

	if got := fileIdentity(t, path); got != originalIdentity {
		t.Errorf("idempotent Create replaced metadata: identity = %q, want %q", got, originalIdentity)
	}

	exists, err := Exists(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}

	if !exists {
		t.Fatal("Exists() = false, want true")
	}

	current, err := CurrentContext(t.Context(), Options{DockerConfigDir: configDir})
	if err != nil {
		t.Fatal(err)
	}

	if current != "neighbor" {
		t.Errorf("CurrentContext() = %q, want %q", current, "neighbor")
	}

	if err := Remove(t.Context(), options); err != nil {
		t.Fatal(err)
	}

	exists, err = Exists(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}

	if exists {
		t.Fatal("Exists() = true after Remove, want false")
	}

	assertNoContextFiles(t, configDir)

	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}

	if string(after) != string(configData) {
		t.Fatalf("Docker config changed to %q, want %q", after, configData)
	}

	if err := Remove(t.Context(), options); err != nil {
		t.Fatalf("second Remove() error = %v, want nil", err)
	}
}

func TestCreateRefusesUnmanagedContext(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	options := Options{
		DockerConfigDir: configDir,
		Name:            testContextName,
		Host:            testContextHost,
	}

	path := metadataPath(configDir, options.Name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	foreign := []byte(
		`{"Name":"sbxr-dev","Metadata":{"Description":"mine"},` +
			`"Endpoints":{"docker":{"Host":"unix:///mine.sock","SkipTLSVerify":false}}}`,
	)
	if err := os.WriteFile(path, foreign, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := Create(t.Context(), options); !errors.Is(err, ErrConflict) {
		t.Fatalf("Create() error = %v, want ErrConflict", err)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if string(after) != string(foreign) {
		t.Fatalf("conflicting context changed to %q, want %q", after, foreign)
	}

	if err := Remove(t.Context(), options); !errors.Is(err, ErrConflict) {
		t.Fatalf("Remove() error = %v, want ErrConflict", err)
	}

	exists, err := Exists(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}

	if !exists {
		t.Fatal("Exists() = false for unmanaged context, want true")
	}
}

func TestCreateRefusesMetadataSymlink(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	options := Options{
		DockerConfigDir: configDir,
		Name:            testContextName,
		Host:            testContextHost,
	}

	target := filepath.Join(configDir, "foreign.json")

	foreign := []byte(`{"Name":"foreign"}`)
	if err := os.WriteFile(target, foreign, 0o600); err != nil {
		t.Fatal(err)
	}

	path := metadataPath(configDir, options.Name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}

	if err := Create(t.Context(), options); err == nil || !strings.Contains(err.Error(), "not a symlink") {
		t.Fatalf("Create() error = %v, want metadata-symlink error", err)
	}

	after, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}

	if string(after) != string(foreign) {
		t.Fatalf("symlink target changed to %q, want %q", after, foreign)
	}
}

func TestCreateValidatesNameAndHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		contextName string
		host        string
	}{
		{name: "empty name", contextName: "", host: validationHostURL},
		{name: "one-character name", contextName: "a", host: validationHostURL},
		{name: "path name", contextName: "../dev", host: validationHostURL},
		{name: "empty host", contextName: testContextName, host: ""},
		{name: "TCP host", contextName: testContextName, host: "tcp://127.0.0.1:2375"},
		{name: "relative socket", contextName: testContextName, host: "unix://relative.sock"},
		{name: "socket query", contextName: testContextName, host: validationHostURL + "?x=1"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := Create(t.Context(), Options{
				DockerConfigDir: t.TempDir(),
				Name:            test.contextName,
				Host:            test.host,
			})
			if err == nil {
				t.Fatal("Create() succeeded, want validation error")
			}
		})
	}
}

func TestCurrentContextDefaultsAndHonorsEnvironment(t *testing.T) {
	configDir := t.TempDir()

	t.Setenv("DOCKER_CONTEXT", "")

	current, err := CurrentContext(t.Context(), Options{DockerConfigDir: configDir})
	if err != nil {
		t.Fatal(err)
	}

	if current != defaultContextName {
		t.Errorf("CurrentContext() = %q, want %q", current, defaultContextName)
	}

	t.Setenv("DOCKER_CONTEXT", "from-environment")

	current, err = CurrentContext(t.Context(), Options{DockerConfigDir: configDir})
	if err != nil {
		t.Fatal(err)
	}

	if current != "from-environment" {
		t.Errorf("CurrentContext() = %q, want environment override", current)
	}
}

func TestCreateHonorsDockerConfigEnvironment(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", configDir)

	options := Options{
		Name: testContextName,
		Host: testContextHost,
	}
	if err := Create(t.Context(), options); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(metadataPath(configDir, options.Name)); err != nil {
		t.Fatal(err)
	}
}

func TestCreateHonorsCanceledContext(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := Create(ctx, Options{
		DockerConfigDir: configDir,
		Name:            testContextName,
		Host:            testContextHost,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Create() error = %v, want context.Canceled", err)
	}

	assertNoContextFiles(t, configDir)
}

func fileIdentity(t *testing.T, path string) string {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("file identity has unsupported system information")
	}

	return fmt.Sprintf("%v:%d", stat.Dev, stat.Ino)
}

func assertNoContextFiles(t *testing.T, configDir string) {
	t.Helper()

	contextsDir := filepath.Join(configDir, "contexts")

	err := filepath.WalkDir(contextsDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !entry.IsDir() {
			t.Errorf("context file remains after removal: %s", path)
		}

		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
