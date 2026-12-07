package docker_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
)

func TestDefaultImage(t *testing.T) {
	ref := os.Getenv("SBXR_E2E_DEFAULT_IMAGE")
	if ref == "" {
		t.Skip("set SBXR_E2E_DEFAULT_IMAGE to verify a default image candidate")
	}

	t.Setenv("SBXR_E2E", "1") // An explicit candidate must run verification, even without the general e2e gate.
	host := fixture.NewVM(t)
	host.MustRun(t, "vm", "create", "defaultimg", "--image", ref, "--disk-gib", "4", "--memory-mib", "1024")
	host.StopOnCleanup(t, "defaultimg")
	host.MustRun(t, "vm", "start", "defaultimg")
	line := host.MustRun(t, "env", "defaultimg")
	command := exec.CommandContext(t.Context(), "sh", "-c", line+`printf '%s' "$DOCKER_HOST"`)

	output, err := command.Output()
	if err != nil {
		t.Fatalf("evaluate env shell line: %v", err)
	}

	socket, ok := strings.CutPrefix(string(output), "unix://")
	if !ok || socket == "" {
		t.Fatalf("env did not select a Unix Docker endpoint: %q", output)
	}

	fixture.WaitDocker(t, host, "defaultimg", socket)

	dockerfile, err := buildDockerfile()
	if err != nil {
		t.Fatal(err)
	}

	build := t.TempDir()
	if err := os.WriteFile(filepath.Join(build, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatal(err)
	}

	fixture.MustDocker(t, socket, nil, "build", "--network=none", "-t", "default-image-test", build)

	if output := fixture.MustDocker(t, socket, nil,
		"run", "--rm", "--network=none", "default-image-test", "cat", "/built"); output != "built" {
		t.Fatalf("nested build: %q", output)
	}

	if output := fixture.MustDocker(
		t,
		socket,
		[]byte("input\n"),
		"run",
		"--rm",
		"--network=none",
		"-i",
		"default-image-test",
		"sh",
		"-c",
		"cat; echo AFTER_EOF",
	); output != "input\nAFTER_EOF\n" {
		t.Fatalf("half-close output: %q", output)
	}

	host.MustRun(t, "vm", "exec", "defaultimg", "--", "sh", "-ec",
		`test -s /usr/share/sbxr/packages.tsv && test -s /usr/share/sbxr/LICENSES.md && `+
			`test -n "$(find /usr/share/doc -maxdepth 2 -name copyright | head -n 1)"`)
}
