package fixture

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// DockerSocketImage serves a real Unix backend that exposes EOF and full-disconnect observations.
func DockerSocketImage(t *testing.T) (string, func()) {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "docker-probe")
	build := exec.CommandContext(
		t.Context(),
		"go",
		"build",
		"-o",
		binary,
		"../internal/fixture/testdata/docker/main.go",
	)

	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build Docker socket fixture: %v %s", err, output)
	}

	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	//nolint:exhaustruct_v5 // The fixture only needs a static entrypoint.
	image := buildImage(t, []imageFile{{"docker-probe", 0o755, data}}, v1.Config{Entrypoint: []string{"/docker-probe"}})

	return publishImage(t, image)
}
