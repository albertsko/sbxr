package backupexclude_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/platform/linux/backupexclude"
)

func TestExcludeCreatesCacheTag(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := backupexclude.Exclude(t.Context(), dir); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "CACHEDIR.TAG"))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(
		string(data),
		"Signature: 8a477f597d28d172789f06886806bc55d\n",
	) {
		t.Fatalf("CACHEDIR.TAG = %q, want standard signature", data)
	}
}

func TestSupportedBackupProfilesOmitPrivateKeys(t *testing.T) {
	t.Parallel()

	sourceRoot := t.TempDir()

	privateDir := filepath.Join(sourceRoot, "private")
	if err := os.Mkdir(privateDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := backupexclude.Exclude(t.Context(), privateDir); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(privateDir, "host.1.key"),
		[]byte("test-private-key"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(sourceRoot, "public.txt"),
		[]byte("public"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	t.Run("gnu_tar", func(t *testing.T) {
		t.Parallel()

		tool := requireTool(t, "tar")
		archive := filepath.Join(t.TempDir(), "backup.tar")
		run(t, nil, tool, "--exclude-caches-all", "-cf", archive, "-C", sourceRoot, ".")
		listing := run(t, nil, tool, "-tf", archive)
		assertPublicOnly(t, listing)
	})

	t.Run("restic", func(t *testing.T) {
		t.Parallel()

		tool := requireTool(t, "restic")
		repository := filepath.Join(t.TempDir(), "repository")

		environment := append(os.Environ(), "RESTIC_PASSWORD=sbxr-test-password")
		run(t, environment, tool, "init", "--repo", repository)
		run(
			t,
			environment,
			tool,
			"backup",
			"--repo",
			repository,
			"--exclude-caches",
			sourceRoot,
		)
		listing := run(t, environment, tool, "ls", "--repo", repository, "latest")
		assertPublicOnly(t, listing)
	})

	t.Run("borg", func(t *testing.T) {
		t.Parallel()

		tool := requireTool(t, "borg")
		repository := filepath.Join(t.TempDir(), "repository")

		environment := append(
			os.Environ(),
			"BORG_UNKNOWN_UNENCRYPTED_REPO_ACCESS_IS_OK=yes",
		)
		run(t, environment, tool, "init", "--encryption=none", repository)
		archive := repository + "::test"
		run(t, environment, tool, "create", "--exclude-caches", archive, sourceRoot)
		listing := run(t, environment, tool, "list", archive)
		assertPublicOnly(t, listing)
	})

	t.Run("rsync", func(t *testing.T) {
		t.Parallel()

		tool := requireTool(t, "rsync")

		destination := filepath.Join(t.TempDir(), "copy")
		if err := os.Mkdir(destination, 0o700); err != nil {
			t.Fatal(err)
		}

		run(
			t,
			nil,
			tool,
			"-a",
			"--filter=- /private/***",
			sourceRoot+"/",
			destination+"/",
		)

		if _, err := os.Stat(filepath.Join(destination, "private", "host.1.key")); !os.IsNotExist(err) {
			t.Fatalf("rsync copied private key: %v", err)
		}

		if _, err := os.Stat(filepath.Join(destination, "public.txt")); err != nil {
			t.Fatalf("rsync omitted public file: %v", err)
		}
	})
}

func requireTool(t *testing.T, name string) string {
	t.Helper()

	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("%s is not installed; the backup-profile job must install it: %v", name, err)
	}

	return path
}

func run(
	t *testing.T,
	environment []string,
	name string,
	args ...string,
) string {
	t.Helper()

	command := exec.CommandContext(t.Context(), name, args...)
	if environment != nil {
		command.Env = environment
	}

	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, output)
	}

	return string(output)
}

func assertPublicOnly(t *testing.T, listing string) {
	t.Helper()

	if strings.Contains(listing, "host.1.key") {
		t.Fatalf("backup contains private key:\n%s", listing)
	}

	if !strings.Contains(listing, "public.txt") {
		t.Fatalf("backup omitted public file:\n%s", listing)
	}
}
