package fixture

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// WorkloadImage serves a static Linux program through a disposable registry.
func WorkloadImage(t *testing.T, args ...string) (string, func()) {
	t.Helper()
	return publishImage(t, workloadImage(t, args...))
}

func workloadImage(t *testing.T, args ...string) v1.Image {
	t.Helper()
	root := t.TempDir()

	source, err := os.ReadFile("../internal/fixture/testdata/workload/main.go")
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(root, "main.go")
	// #nosec G703 -- path is a fixed child of t.TempDir, not derived from source contents.
	if err := os.WriteFile(path, source, 0o600); err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(root, "workload")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, path)

	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build guest fixture: %v\n%s", err, output)
	}

	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}

	//nolint:exhaustruct_v5 // The image sets only the process metadata needed by this fixture.
	image := buildImage(
		t,
		[]imageFile{{"workload", 0o755, data}},
		v1.Config{Entrypoint: []string{"/workload"}, Cmd: args, User: "123:456"},
	)

	return image
}
