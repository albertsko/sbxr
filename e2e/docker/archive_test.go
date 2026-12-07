package docker_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

func TestDockerArchiveVolume(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)
	host.StopOnCleanup(t, "docker-source")
	host.StopOnCleanup(t, "docker-restored")

	ref, closeRegistry := fixture.UpstreamImage(t, "SBXR_E2E_DOCKER", func(config *v1.Config) {
		config.Entrypoint = []string{"/bin/sh", "-c"}
		config.Cmd = []string{
			"set -e; mount -t tmpfs tmpfs /run; " +
				"exec dockerd --host=unix:///var/run/docker.sock --storage-driver=vfs " +
				"--iptables=false --ip6tables=false --bridge=none",
		}
	})
	defer closeRegistry()

	host.MustRun(t, "vm", "create", "docker-source", "--image", ref, "--disk-gib", "4", "--memory-mib", "1024")
	host.MustRun(t, "vm", "start", "docker-source")
	socket := fixture.DockerSocket(host, "docker-source")
	fixture.WaitDocker(t, host, "docker-source", socket)

	fixture.MustDocker(t, socket, archiveVolumeImage(t), "load")
	fixture.MustDocker(t, socket, nil, "run", "--rm", "--pull=never", "--network=none",
		"-v", "saved:/data", "archive-test", "sh", "-c", "printf persistent > /data/value")
	host.MustRun(t, "vm", "stop", "docker-source")

	archive := filepath.Join(t.TempDir(), "docker.tar.zst")
	for _, args := range [][]string{
		{"vm", "export", "docker-source", archive},
		{"vm", "import", archive, "docker-restored"},
	} {
		if output, err := fixture.ArchiveCommand(t, host, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, output)
		}
	}

	host.MustRun(t, "vm", "start", "docker-restored")
	line := host.MustRun(t, "env", "docker-restored")
	command := exec.CommandContext(t.Context(), "sh", "-c", line+`printf '%s' "$DOCKER_HOST"`)

	output, err := command.Output()
	if err != nil {
		t.Fatalf("evaluate restored env: %v", err)
	}

	restoredSocket, ok := strings.CutPrefix(string(output), "unix://")
	if !ok || restoredSocket != fixture.DockerSocket(host, "docker-restored") || restoredSocket == socket {
		t.Fatalf("restored Docker endpoint: %q", output)
	}

	fixture.WaitDocker(t, host, "docker-restored", restoredSocket)

	if output := fixture.MustDocker(t, restoredSocket, nil, "run", "--rm", "--pull=never", "--network=none",
		"-v", "saved:/data", "archive-test", "cat", "/data/value"); output != "persistent" {
		t.Fatalf("restored named volume: %q", output)
	}

	host.MustRun(t, "vm", "stop", "docker-restored")
}

func archiveVolumeImage(t *testing.T) []byte {
	t.Helper()

	value := os.Getenv("SBXR_E2E_ALPINE")
	if value == "" {
		t.Fatal("missing fixture input SBXR_E2E_ALPINE; run with mise exec")
	}

	reference, err := name.ParseReference(value)
	if err != nil {
		t.Fatal(err)
	}

	image, err := remote.Image(reference, remote.WithContext(t.Context()),
		remote.WithPlatform(v1.Platform{OS: "linux", Architecture: runtime.GOARCH}))
	if err != nil {
		t.Fatal(err)
	}

	tag, err := name.NewTag("archive-test:latest")
	if err != nil {
		t.Fatal(err)
	}

	var archive bytes.Buffer
	if err := tarball.Write(tag, image, &archive); err != nil {
		t.Fatal(err)
	}

	return archive.Bytes()
}
