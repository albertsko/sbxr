package fixture

import (
	"archive/tar"
	"bytes"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// WorkloadImage serves a static Linux program through a disposable registry.
func WorkloadImage(t *testing.T, args ...string) (string, func()) {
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

	var archive bytes.Buffer

	writer := tar.NewWriter(&archive)
	//nolint:exhaustruct_v5 // The fixture is a regular executable with default ownership.
	if err := writer.WriteHeader(&tar.Header{Name: "workload", Mode: 0o755, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}

	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	layer, err := tarball.LayerFromOpener(
		func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(archive.Bytes())), nil },
	)
	if err != nil {
		t.Fatal(err)
	}

	image, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}

	config, err := image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}

	config.Architecture, config.OS = runtime.GOARCH, "linux"
	config.Config.Entrypoint = []string{"/workload"}
	config.Config.Cmd = args
	config.Config.User = "123:456"

	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)

	ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://") + "/workload:latest")
	if err != nil {
		t.Fatal(err)
	}

	if err := remote.Write(ref, image, remote.WithContext(t.Context())); err != nil {
		t.Fatal(err)
	}

	return ref.Name(), server.Close
}
