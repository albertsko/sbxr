package engine

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const fixture = `#!/bin/sh
case "$*" in
  "context inspect --format {{.Endpoints.docker.Host}}") echo "$ENDPOINT" ;;
  "--host unix:///docker.sock image inspect -- sample"|"--url unix:///podman.sock image exists -- sample")
    echo "$DIAG" >&2
    exit "$STATUS" ;;
  "--host unix:///docker.sock image save -- sample"|"--url unix:///podman.sock image save -- sample")
    /bin/cat "$IMAGE"
    exit "$SAVE_STATUS" ;;
  *) echo "unexpected command: $*" >&2
     exit 99 ;;
esac
`

func archive(t *testing.T) []byte {
	t.Helper()

	cfg := fmt.Sprintf(`{"architecture":%q,"os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`, runtime.GOARCH)
	name := fmt.Sprintf("%x.json", sha256.Sum256([]byte(cfg)))

	var data bytes.Buffer

	w := tar.NewWriter(&data)
	for path, content := range map[string]string{
		name:            cfg,
		"manifest.json": fmt.Sprintf(`[{"Config":%q,"Layers":[]}]`, name),
	} {
		if err := w.WriteHeader(&tar.Header{Name: path, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}

		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return data.Bytes()
}

func TestOpen(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("ENDPOINT", "unix:///docker.sock")
	t.Setenv("CONTAINER_CONNECTION", "")
	t.Setenv("CONTAINER_HOST", "unix:///podman.sock")
	t.Setenv("IMAGE", filepath.Join(dir, "image.tar"))
	t.Setenv("DIAG", "")
	t.Setenv("STATUS", "0")
	t.Setenv("SAVE_STATUS", "0")

	const limit = 1 << 20

	if _, err := Open(t.Context(), docker, "sample", limit); !errors.Is(err, ErrMissing) {
		t.Fatalf("uninstalled engine: %v", err)
	}

	t.Run("not executable", func(t *testing.T) {
		path := t.TempDir()
		t.Setenv("PATH", path)

		if err := os.WriteFile(filepath.Join(path, docker), nil, 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := Open(t.Context(), docker, "sample", limit); err == nil || errors.Is(err, ErrMissing) {
			t.Fatalf("permission failure: %v", err)
		}
	})

	if err := os.WriteFile(os.Getenv("IMAGE"), archive(t), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, kind := range []string{docker, podman} {
		if err := os.WriteFile(filepath.Join(dir, kind), []byte(fixture), 0o700); err != nil {
			t.Fatal(err)
		}

		a, err := Open(t.Context(), kind, "sample", limit)
		if err != nil {
			t.Fatal(err)
		}

		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, kind, status, diag string
		missing                  bool
	}{
		{"docker absent", docker, "1", "Error response from daemon: No such image: sample", true},
		{"docker offline", docker, "1", "Cannot connect to daemon", false},
		{"docker denied", docker, "1", "permission denied", false},
		{"podman absent", podman, "1", "", true},
		{"podman offline", podman, "125", "connection refused", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("STATUS", tc.status)
			t.Setenv("DIAG", tc.diag)

			_, err := Open(t.Context(), tc.kind, "sample", limit)
			if err == nil || errors.Is(err, ErrMissing) != tc.missing || !strings.Contains(err.Error(), tc.diag) && !tc.missing {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}

	for _, key := range []string{"DOCKER_HOST", "ENDPOINT", "CONTAINER_HOST", "SAVE_STATUS", "limit"} {
		t.Run(key, func(t *testing.T) {
			kind, size := docker, int64(limit)

			switch key {
			case "limit":
				size = 1
			case "SAVE_STATUS":
				t.Setenv(key, "1")
			case "CONTAINER_HOST":
				kind = podman

				t.Setenv(key, "ssh://remote")
			default:
				t.Setenv(key, "tcp://remote")
			}

			a, err := Open(t.Context(), kind, "sample", size)
			if a != nil || err == nil || errors.Is(err, ErrMissing) || strings.Contains(err.Error(), "unexpected command") {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
}
