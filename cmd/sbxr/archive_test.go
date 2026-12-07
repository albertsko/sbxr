//nolint:paralleltest // Archive CLI tests use private process environment.
package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	archiveLinuxOS      = "linux"
	archiveExportVerb   = "export"
	archiveImportVerb   = "import"
	archiveSourceName   = "source"
	archiveRestoredName = "restored"
	archiveSecretName   = "local-secret"
	archiveAuthHeader   = "Authorization"
	archiveAuthTemplate = "Bearer {secret}"
	archiveArgsError    = "accepts 2 arg(s)"
	archiveAPIHost      = "api.example"
)

func archiveCommandFixture(t *testing.T, credentials []vm.Credential) (vmstore.Store, string) {
	t.Helper()
	store := daemonTestStore(t)
	config := vm.DefaultConfig(
		vm.Image{Ref: "archive-fixture", Digest: "sha256:" + strings.Repeat("a", 64)},
		runtime.GOARCH,
	)
	config.DiskGiB = 1
	config.Autostart = true

	config.Credentials = credentials
	if err := store.Create(archiveSourceName, config, func(_ string, _ *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}

	return store, filepath.Join(filepath.Dir(store.State), "VM's archive.tar.zst")
}

func TestArchiveCommandsOffline(t *testing.T) {
	store, filename := archiveCommandFixture(t, nil)
	for _, args := range [][]string{
		{"vm", archiveExportVerb, archiveSourceName, filename},
		{"vm", archiveImportVerb, filename, archiveRestoredName},
	} {
		var stdout, stderr bytes.Buffer
		if err := run(args, &stdout, &stderr); err != nil {
			t.Fatalf("%v: %v; stderr=%q", args, err, stderr.String())
		}

		if stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("streams: stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
	}

	config, err := store.Read(archiveRestoredName)
	if err != nil || config.Autostart || len(config.Credentials) != 0 {
		t.Fatalf("import config: %+v, %v", config, err)
	}

	for _, path := range []string{store.Cache, store.Run} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("offline command created %s: %v", path, err)
		}
	}
}

func TestImportDroppedHostDiagnostics(t *testing.T) {
	store, filename := archiveCommandFixture(t, []vm.Credential{
		{Host: "z.example", Secret: archiveSecretName, Header: archiveAuthHeader, Template: archiveAuthTemplate},
		{Host: archiveAPIHost, Secret: archiveSecretName, Header: archiveAuthHeader, Template: archiveAuthTemplate},
	})
	if err := store.Export(t.Context(), archiveSourceName, filename); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if err := run([]string{"vm", archiveImportVerb, filename, archiveRestoredName}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}

	want := "Dropped credential rule for api.example; re-add with " +
		"sbxr vm cred add restored --host api.example --secret SECRET\n" +
		"Dropped credential rule for z.example; re-add with " +
		"sbxr vm cred add restored --host z.example --secret SECRET\n"
	if stdout.Len() != 0 || stderr.String() != want {
		t.Fatalf("stdout=%q stderr=%q, want %q", stdout.String(), stderr.String(), want)
	}

	config, err := store.Read(archiveRestoredName)
	if err != nil || len(config.Credentials) != 0 {
		t.Fatalf("credentials survived: %+v, %v", config, err)
	}
}

func TestArchiveCommandErrors(t *testing.T) {
	store, filename := archiveCommandFixture(t, nil)
	if err := os.WriteFile(filename, []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{archiveExportVerb}, archiveArgsError},
		{[]string{archiveImportVerb, filename}, archiveArgsError},
		{[]string{archiveExportVerb, archiveSourceName, filename, "extra"}, archiveArgsError},
		{[]string{archiveImportVerb, filename, archiveRestoredName, "extra"}, archiveArgsError},
		{[]string{archiveExportVerb, "../invalid-archive-name", filename}, "name must contain"},
		{[]string{archiveImportVerb, filename, "../invalid-archive-name"}, "name must contain"},
		{[]string{archiveExportVerb, archiveSourceName, filename}, "file already exists"},
		{[]string{archiveImportVerb, filename, archiveSourceName}, "exist"},
		{[]string{archiveImportVerb, filename, "malformed"}, "import VM"},
	} {
		var stdout, stderr bytes.Buffer

		err := run(append([]string{"vm"}, test.args...), &stdout, &stderr)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%v: error=%v, want %q", test.args, err, test.want)
		}

		if stdout.Len() != 0 || stderr.Len() != 0 {
			t.Errorf("failed command streams: %q %q", stdout.String(), stderr.String())
		}
	}

	lock, err := store.Lock(archiveSourceName)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = lock.Close() }()

	for _, args := range [][]string{
		{archiveExportVerb, archiveSourceName, filename + ".busy"},
		{archiveImportVerb, filename, archiveSourceName},
	} {
		err := run(append([]string{"vm"}, args...), io.Discard, io.Discard)
		if !errors.Is(err, vmstore.ErrBusy) || !strings.Contains(err.Error(), "stop it first") {
			t.Errorf("busy %v: %v", args, err)
		}
	}

	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{archiveExportVerb, archiveImportVerb} {
		command := vmCommand()
		command.SilenceErrors, command.SilenceUsage = true, true
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)

		command.SetArgs([]string{name, archiveSourceName, filename + ".cancelled"})

		if name == archiveImportVerb {
			command.SetArgs([]string{name, filename, "cancelled"})
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		if err := command.ExecuteContext(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled %s: %v", name, err)
		}

		if _, err := os.Stat(filename + ".cancelled"); !os.IsNotExist(err) {
			t.Fatalf("cancelled command published archive: %v", err)
		}

		if _, err := store.Read("cancelled"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cancelled command published VM: %v", err)
		}
	}
}

func TestImportDiagnosticWriterFailure(t *testing.T) {
	store, filename := archiveCommandFixture(t, []vm.Credential{
		{Host: archiveAPIHost, Secret: archiveSecretName, Header: archiveAuthHeader, Template: archiveAuthTemplate},
	})
	if err := store.Export(t.Context(), archiveSourceName, filename); err != nil {
		t.Fatal(err)
	}

	reader, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = reader.Close() }()

	var stdout bytes.Buffer

	err = run([]string{"vm", archiveImportVerb, filename, archiveRestoredName}, &stdout, reader)
	if err == nil || !strings.Contains(err.Error(), "VM was imported but writing credential diagnostics failed") {
		t.Fatalf("writer failure: %v", err)
	}

	if _, err := store.Read(archiveRestoredName); err != nil {
		t.Fatalf("published VM missing: %v", err)
	}

	if stdout.Len() != 0 {
		t.Fatalf("stdout=%q", stdout.String())
	}
}

func TestImportExistingSecretName(t *testing.T) {
	store, filename := archiveCommandFixture(t, []vm.Credential{
		{Host: archiveAPIHost, Secret: archiveSecretName, Header: archiveAuthHeader, Template: archiveAuthTemplate},
	})
	secretPath := filepath.Join(store.State, "secrets.json")
	secretData := []byte("[\"local-secret\"]\n")

	if runtime.GOOS == archiveLinuxOS {
		directory := filepath.Join(store.State, "secrets")
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}

		secretPath = filepath.Join(directory, archiveSecretName)
		secretData = []byte("distinctive-secret-value")
	}

	if err := os.WriteFile(secretPath, secretData, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := store.Export(t.Context(), archiveSourceName, filename); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if err := run([]string{"vm", archiveImportVerb, filename, archiveRestoredName}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}

	config, err := store.Read(archiveRestoredName)
	if err != nil || len(config.Credentials) != 0 {
		t.Fatalf("existing secret kept rule: %+v, %v", config, err)
	}

	data, err := os.ReadFile(secretPath)
	if err != nil || !bytes.Equal(data, secretData) {
		t.Fatalf("secret storage changed: %v", err)
	}

	if stdout.Len() != 0 || strings.Contains(stderr.String(), archiveSecretName) ||
		strings.Contains(stderr.String(), "distinctive-secret-value") {
		t.Fatalf("streams: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	if err := os.Truncate(filename, 20); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()

	if err := run([]string{"vm", archiveImportVerb, filename, "invalid"}, &stdout, &stderr); err == nil {
		t.Fatal("accepted truncated archive")
	}

	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("failed verification claimed mutation: %q %q", stdout.String(), stderr.String())
	}

	if _, err := store.Read("invalid"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed verification published VM: %v", err)
	}
}

func TestArchiveUpgradeFailure(t *testing.T) {
	store, filename := archiveCommandFixture(t, nil)
	previous := version
	version = "0.2.9"

	t.Cleanup(func() { version = previous })
	daemonTestServer(t, store, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sbxr-Version", "0.2.0")

		if r.URL.Path == upgradeDetachEndpoint {
			http.Error(w, "archive upgrade unavailable", http.StatusInternalServerError)
			return
		}

		_, _ = io.WriteString(w, "[]")
	})

	for _, args := range [][]string{
		{"vm", archiveExportVerb, archiveSourceName, filename},
		{"vm", archiveImportVerb, filename, archiveRestoredName},
	} {
		var stdout, stderr bytes.Buffer
		if err := run(args, &stdout, &stderr); err != nil {
			t.Fatalf("offline operation blocked: %v", err)
		}

		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "archive upgrade unavailable") {
			t.Fatalf("upgrade failure streams: %q %q", stdout.String(), stderr.String())
		}
	}

	if _, err := os.Stat(filepath.Join(store.Run, "vms")); !os.IsNotExist(err) {
		t.Fatalf("started VM: %v", err)
	}
}
