package fixture

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// ExecCgroupImage runs workload package integration tests against the VM kernel.
func ExecCgroupImage(t *testing.T) (string, func()) {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "exec.test")
	command := exec.CommandContext(t.Context(), "go", "test", "-c", "-o", binary, "../../internal/guest/workload")

	command.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build exec tests: %v %s", err, output)
	}

	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	//nolint:exhaustruct_v5 // The fixture only needs its executable and test mode.
	image := buildImage(t, []imageFile{{"exec.test", 0o755, data}}, v1.Config{
		Entrypoint: []string{"/exec.test"}, Cmd: []string{"-test.run=^TestExecCgroupIdle$", "-test.timeout=0"},
		Env: []string{"SBXR_EXEC_CGROUP_TEST=1"}, User: "0",
	})

	return publishImage(t, image)
}
