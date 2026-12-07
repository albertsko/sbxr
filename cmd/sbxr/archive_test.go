//nolint:paralleltest // Archive CLI tests use private process environment.
package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

const (
	archiveConfigMember = "vm.json"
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
		{[]string{archiveImportVerb, filename, "malformed"}, "read archive stream failed"},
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

	if _, err := store.Read("malformed"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("malformed import published VM: %v", err)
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
		if !errors.Is(err, vmstore.ErrBusy) {
			t.Fatalf("busy %v: %v", args, err)
		}

		if args[0] == archiveExportVerb && !strings.Contains(err.Error(), "stop it first") {
			t.Errorf("busy export lacks stop hint: %v", err)
		}

		if args[0] == archiveImportVerb &&
			(!strings.Contains(err.Error(), "unused name") || strings.Contains(err.Error(), "sbxr vm stop")) {
			t.Errorf("busy import must advise destination contention: %v", err)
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

		err := command.ExecuteContext(ctx)
		if !errors.Is(err, context.Canceled) || strings.Count(err.Error(), name+" VM:") != 1 {
			t.Errorf("cancelled %s must have one operation prefix: %v", name, err)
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

func TestImportRemovesRulesWithoutChangingSecretStorage(t *testing.T) {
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

func TestImportErrorsHideArchiveData(t *testing.T) {
	const marker = "PRIVATE-ARCHIVE-MARKER"

	store := daemonTestStore(t)

	manifest := fmt.Sprintf(
		`{"version":1,"boot_abi":1,"arch":%q,
 "config":{"size":2,"sha256":"sha256:%s"},
 "disk":{"size":1,"sha256":"sha256:%s"}}`,
		runtime.GOARCH,
		strings.Repeat("a", 64),
		strings.Repeat("a", 64),
	)
	for _, test := range []struct{ name, manifest, config, member string }{
		{"architecture", strings.Replace(manifest, runtime.GOARCH, marker, 1), "{}", archiveConfigMember},
		{
			"manifest unknown key", strings.Replace(manifest, `"version":1`, `"`+marker+`":1`, 1),
			"{}", archiveConfigMember,
		},
		{
			"manifest type", strings.Replace(manifest, `"version":1`, `"version":"`+marker+`"`, 1),
			"{}", archiveConfigMember,
		},
		{"config unknown key", manifest, `{"` + marker + `":1}`, archiveConfigMember},
		{"tar name", manifest, "{}", marker},
	} {
		t.Run(test.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "private.zst")

			var encoded bytes.Buffer

			encoder, err := zstd.NewWriter(&encoded)
			if err != nil {
				t.Fatal(err)
			}

			writer := tar.NewWriter(encoder)
			for _, member := range []struct{ name, data string }{
				{test.member, test.config}, {"disk.raw", "x"}, {"manifest.json", test.manifest},
			} {
				if err := writer.WriteHeader(
					&tar.Header{
						Name:     member.name,
						Size:     int64(len(member.data)),
						Typeflag: tar.TypeReg,
						Format:   tar.FormatGNU,
					},
				); err != nil {
					t.Fatal(err)
				}

				if _, err := io.WriteString(writer, member.data); err != nil {
					t.Fatal(err)
				}
			}

			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}

			if err := encoder.Close(); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(filename, encoded.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}

			var stdout, stderr bytes.Buffer

			err = run([]string{"vm", archiveImportVerb, filename, "rejected"}, &stdout, &stderr)
			if err == nil {
				t.Fatal("accepted private malformed archive")
			}

			fmt.Fprintln(&stderr, "sbxr:", err)

			if strings.Contains(stderr.String(), marker) || stdout.Len() != 0 {
				t.Fatalf("archive bytes in final diagnostic: %q %q", stdout.String(), stderr.String())
			}

			if _, err := store.Read("rejected"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("published rejected VM: %v", err)
			}
		})
	}
}

func TestImportLocalWriteFailure(t *testing.T) {
	const limitFileEnv = "SBXR_TEST_IMPORT_LIMIT_FILE"
	if filename := os.Getenv(limitFileEnv); filename != "" {
		signal.Ignore(unix.SIGXFSZ)

		if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: 1 << 20, Max: 1 << 20}); err != nil {
			t.Fatal(err)
		}

		var stdout, stderr bytes.Buffer

		err := run([]string{"vm", archiveImportVerb, filename, "limited"}, &stdout, &stderr)
		if !errors.Is(err, unix.EFBIG) {
			t.Fatalf("lost local write error: %v", err)
		}

		fmt.Fprintln(&stderr, "sbxr:", err)

		if !strings.Contains(stderr.String(), "write sparse disk") ||
			!strings.Contains(stderr.String(), unix.EFBIG.Error()) ||
			strings.Contains(stderr.String(), "read archive stream failed") ||
			stdout.Len() != 0 {
			t.Fatalf("local write diagnostic: stdout=%q stderr=%q", stdout.String(), stderr.String())
		}

		return
	}

	store, filename := archiveCommandFixture(t, nil)

	disk, err := os.OpenFile(filepath.Join(store.State, "vms", archiveSourceName, "disk.raw"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = disk.Close() }()

	if _, err := disk.WriteAt([]byte{1}, 2<<20); err != nil {
		t.Fatal(err)
	}

	if err := disk.Close(); err != nil {
		t.Fatal(err)
	}

	if err := store.Export(t.Context(), archiveSourceName, filename); err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestImportLocalWriteFailure$")

	command.Env = append(os.Environ(), limitFileEnv+"="+filename)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("limited import: %v\n%s", err, output)
	}

	if _, err := store.Read("limited"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local write failure published VM: %v", err)
	}
}

func TestImportPublishedDiagnostics(t *testing.T) {
	syncErr := fmt.Errorf("sync imported directory: %w", state.ErrDurability)

	for _, published := range []bool{false, true} {
		var output bytes.Buffer

		result := vmstore.ImportResult{Published: published, DroppedHosts: []string{archiveAPIHost}}

		err := reportImportedVM(archiveRestoredName, result, syncErr, &output)
		if !errors.Is(err, state.ErrDurability) {
			t.Fatalf("lost sync error: %v", err)
		}

		want := ""
		if published {
			want = "Dropped credential rule for api.example; re-add with " +
				"sbxr vm cred add restored --host api.example --secret SECRET\n"
		}

		if output.String() != want {
			t.Errorf("published=%t diagnostics=%q want=%q", published, output.String(), want)
		}
	}

	file, err := os.CreateTemp(t.TempDir(), "closed-writer")
	if err != nil {
		t.Fatal(err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	result := vmstore.ImportResult{Published: true, DroppedHosts: []string{archiveAPIHost}}

	err = reportImportedVM(archiveRestoredName, result, syncErr, file)
	if !errors.Is(err, state.ErrDurability) || !errors.Is(err, os.ErrClosed) ||
		!strings.Contains(err.Error(), "VM was imported") {
		t.Fatalf("published sync and writer errors: %v", err)
	}
}
