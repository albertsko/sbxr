package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	host "github.com/albertsko/sbxr/internal/host/runtime"
)

func sandbox(t *testing.T, root string) []string {
	t.Helper()

	state := filepath.Join(root, "state")

	dir := filepath.Dir(host.DockerPath(filepath.Join(state, "sbxr"), "dev"))
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("runtime directory already exists: %s", dir)
	}

	t.Cleanup(func() {
		// The coordinator may still be creating its idle-exit lock after the last stop.
		waitForIdle(t, dir)

		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("clean runtime sockets: %v", err)
		}
	})

	return []string{
		"HOME=" + root, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir(),
		"XDG_STATE_HOME=" + state, "XDG_CACHE_HOME=" + root + "/cache", "XDG_CONFIG_HOME=" + root + "/config",
	}
}

func waitForIdle(t *testing.T, dir string) {
	t.Helper()

	lock, err := os.Open(filepath.Join(dir, "daemon.lock"))
	if errors.Is(err, os.ErrNotExist) {
		return
	}

	if err != nil {
		t.Error(err)
		return
	}

	defer lock.Close()

	deadline := time.Now().Add(5 * time.Second)

	for {
		err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EWOULDBLOCK) || time.Now().After(deadline) {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	if err != nil {
		t.Errorf("waiting for idle daemon exit: %v", err)
	}
}

func TestOfflineBoot(t *testing.T) {
	t.Parallel()

	binary := os.Getenv("SBXR_E2E_BINARY")
	if binary == "" {
		t.Skip("set SBXR_E2E_BINARY to a signed local build")
	}

	root := t.TempDir()
	env := sandbox(t, root)
	run := func(args ...string) string {
		t.Helper()

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		var out, diag bytes.Buffer

		cmd := exec.CommandContext(ctx, binary, args...)

		cmd.Env, cmd.Stdout, cmd.Stderr = env, &out, &diag
		if err := cmd.Run(); err != nil {
			if args[0] == startCommand {
				name := "dev"
				if len(args) > 1 {
					name = args[1]
				}

				logBootFailure(t, root, name)
			}

			t.Fatalf("sbxr %q: %v\n%s\n%s", args, err, out.String(), diag.String())
		}

		return out.String()
	}

	archive := fixture(t, root)
	run("add", "dev", "--archive", archive, "--disk", "256MiB", "--mem", "512MiB")

	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		for _, name := range []string{"dev", "restored"} {
			cmd := exec.CommandContext(ctx, binary, "stop", name, "--force")
			cmd.Env = env
			_ = cmd.Run()
		}
	})

	const marker = "exact argument $HOME *"

	for _, args := range [][]string{{"exec", "--", "/probe", marker}, {"exec", "--", "/probe"}} {
		run("start")

		if got := run(args...); got != marker+"\n" {
			t.Fatalf("guest stdout = %q", got)
		}

		run("stop")
	}

	backup := filepath.Join(root, "backup.tar.zst")
	run("export", backup)
	run("import", backup, "restored")
	run("start", "restored")

	if got := run("exec", "restored", "--", "/probe"); got != marker+"\n" {
		t.Fatalf("restored guest stdout = %q", got)
	}

	run("stop", "restored")
	run("rm", "restored")
	run("rm", "dev")
}

func fixture(t *testing.T, dir string) string {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", dir+"/probe", "./testdata/probe")

	cmd.Env = append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build probe: %v: %s", err, out)
	}

	probe, err := os.ReadFile(dir + "/probe")
	if err != nil {
		t.Fatal(err)
	}

	var layer, archive bytes.Buffer

	files := tar.NewWriter(&layer)
	write(t, files, "probe", probe)

	if err := files.Close(); err != nil {
		t.Fatal(err)
	}

	layout := tar.NewWriter(&archive)
	write(t, layout, "oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))

	blob := func(kind string, data []byte) map[string]any {
		hash := fmt.Sprintf("%x", sha256.Sum256(data))
		write(t, layout, "blobs/sha256/"+hash, data)

		return map[string]any{"mediaType": "application/vnd.oci.image." + kind, "size": len(data), "digest": "sha256:" + hash}
	}
	jsonBytes := func(v any) []byte {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}

		return data
	}
	payload := blob("layer.v1.tar", layer.Bytes())
	settings := blob("config.v1+json", jsonBytes(map[string]any{
		"os": "linux", "architecture": runtime.GOARCH,
		"rootfs": map[string]any{"type": "layers", "diff_ids": []any{payload["digest"]}},
	}))
	manifest := blob("manifest.v1+json", jsonBytes(map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": settings, "layers": []any{payload},
	}))
	write(t, layout, "index.json", jsonBytes(map[string]any{"schemaVersion": 2, "manifests": []any{manifest}}))

	if err := layout.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "image.tar")
	if err := os.WriteFile(path, archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func write(t *testing.T, w *tar.Writer, name string, data []byte) {
	t.Helper()

	if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}

	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
}
