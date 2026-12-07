package fixture

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/albertsko/sbxr/internal/host/roots"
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

	paths := make([]string, 0, 2)

	for _, name := range []string{"main.go", "https.go"} {
		source, err := os.ReadFile("../internal/fixture/testdata/workload/" + name)
		if err != nil {
			t.Fatal(err)
		}

		path := filepath.Join(root, name)
		// #nosec G703 -- name comes from the fixed source list above.
		if err := os.WriteFile(path, source, 0o600); err != nil {
			t.Fatal(err)
		}

		paths = append(paths, path)
	}

	binary := filepath.Join(root, "workload")
	argsBuild := append([]string{"build", "-o", binary}, paths...)
	build := exec.CommandContext(t.Context(), "go", argsBuild...)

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
		[]imageFile{{"workload", 0o755, data}, {"etc/ssl/certs/ca-certificates.crt", 0o444, roots.PEM()}},
		v1.Config{Entrypoint: []string{"/workload"}, Cmd: args, User: nonRootUser},
	)

	return image
}
