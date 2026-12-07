package docker_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
)

func TestDefaultImage(t *testing.T) {
	ref := os.Getenv("SBXR_E2E_DEFAULT_IMAGE")
	if ref == "" {
		t.Skip("set SBXR_E2E_DEFAULT_IMAGE to verify a default image candidate")
	}

	dockerfile, err := buildDockerfile()
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("SBXR_E2E", "1") // An explicit candidate must run verification, even without the general e2e gate.
	host := fixture.NewVM(t)
	host.MustRun(t, "vm", "create", "defaultimg", "--image", ref, "--disk-gib", "4", "--memory-mib", "1024")
	host.StopOnCleanup(t, "defaultimg")
	host.MustRun(t, "vm", "start", "defaultimg")
	socket := evalDockerSocket(t, host.MustRun(t, "env", "defaultimg"))
	fixture.WaitDocker(t, host, "defaultimg", socket)
	assertNestedDockerWorkload(t, socket, "default-image-test", dockerfile)

	host.MustRun(t, "vm", "exec", "defaultimg", "--", "sh", "-ec",
		`test -s /usr/share/sbxr/packages.tsv && test -s /usr/share/sbxr/LICENSES.md && `+
			`test -n "$(find /usr/share/doc -maxdepth 2 -name copyright | head -n 1)"`)
}

func TestDefaultImageMissingBuildInput(t *testing.T) {
	t.Parallel()

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), binary, "-test.run=^TestDefaultImage$")
	command.Env = append(os.Environ(), "SBXR_E2E_DEFAULT_IMAGE=invalid-candidate", "SBXR_E2E_ALPINE=",
		"PATH="+t.TempDir())

	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "missing fixture input SBXR_E2E_ALPINE") {
		t.Fatalf("missing build input must fail before VM setup: %v\n%s", err, output)
	}
}
