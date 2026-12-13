package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	execCommand  = "exec"
	startCommand = "start"
	probePath    = "/probe"
)

type lifecycleCLI struct {
	binary string
	env    []string
	root   string
}

func lifecycle(t *testing.T, names ...string) lifecycleCLI {
	t.Helper()

	binary := os.Getenv("SBXR_E2E_BINARY")
	if binary == "" {
		t.Skip("set SBXR_E2E_BINARY to a signed local build")
	}

	root := t.TempDir()
	cli := lifecycleCLI{binary: binary, root: root, env: sandbox(t, root)}
	archive := fixture(t, root)

	for _, name := range names {
		cli.add(t, name, archive)
	}

	return cli
}

func (cli lifecycleCLI) add(t *testing.T, name, archive string) {
	t.Helper()

	cli.run(t, 0, "add", name, "--archive", archive, "--disk", "256MiB", "--mem", "512MiB")
	cli.cleanup(t, name)
}

func (cli lifecycleCLI) cleanup(t *testing.T, name string) {
	t.Helper()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		cmd := exec.CommandContext(ctx, cli.binary, "stop", name, "--force")
		cmd.Env = cli.env

		if out, err := cmd.CombinedOutput(); err != nil && !bytes.Contains(out, []byte("cannot reach")) {
			t.Errorf("cleanup %s: %v: %s", name, err, out)
		}
	})
}

func (cli lifecycleCLI) run(t *testing.T, code int, args ...string) string {
	t.Helper()

	budget := time.Minute
	if len(args) > 0 && args[0] == startCommand {
		budget = 2 * time.Minute
	}

	return cli.runWithin(t, budget, code, args...)
}

func (cli lifecycleCLI) runWithin(t *testing.T, budget time.Duration, code int, args ...string) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()

	var diag bytes.Buffer

	cmd := exec.CommandContext(ctx, cli.binary, args...)
	cmd.Env, cmd.Stderr = cli.env, &diag

	out, err := cmd.Output()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
		if len(args) > 0 && args[0] == startCommand {
			name := quickstartVM
			if len(args) > 1 {
				name = args[1]
			}

			logBootFailure(t, cli.root, name)
		}

		t.Fatalf("sbxr %q: want exit %d, got %v\n%s\n%s", args, code, err, out, diag.String())
	}

	if code != 0 {
		return diag.String()
	}

	return string(out)
}

func logBootFailure(t *testing.T, root, name string) {
	t.Helper()

	for _, file := range []string{"console.log", "owner.log"} {
		f, err := os.Open(filepath.Join(root, "state", "sbxr", "vms", name, file))
		if err != nil {
			continue
		}

		data, _ := io.ReadAll(io.LimitReader(f, 4096))
		_ = f.Close()

		t.Logf("%s: %s", file, data)
	}
}

func (cli lifecycleCLI) probe(t *testing.T, name, want string, args ...string) {
	t.Helper()

	if got := cli.run(t, 0, append([]string{execCommand, name, "--", probePath}, args...)...); got != want+"\n" {
		t.Fatalf("%s: guest stdout = %q, want %q", name, got, want+"\n")
	}
}

func TestRunningVMLock(t *testing.T) {
	t.Parallel()

	const name = "locked"

	cli := lifecycle(t, name)
	cli.run(t, 0, "start", name)
	cli.probe(t, name, "original", "original")

	for _, args := range [][]string{{"start", name}, {"rm", name}, {configCommand, name, "--cpu", "3"}} {
		if diag := cli.run(t, 1, args...); !strings.Contains(diag, "running") {
			t.Errorf("sbxr %q: expected running VM diagnostic, got %q", args, diag)
		}
	}

	cli.probe(t, name, "original")
	cli.run(t, 0, "stop", name)
	cli.run(t, 0, configCommand, name, "--cpu", "3")
}

func TestConcurrentExec(t *testing.T) {
	t.Parallel()

	cli := lifecycle(t, "dev")
	cli.run(t, 0, "start", "dev")
	cli.probe(t, "dev", "shared", "shared")

	for i := range 4 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			cli.probe(t, "dev", "shared")
		})
	}
}

func TestForceRestartIsolation(t *testing.T) {
	t.Parallel()

	cli := lifecycle(t, "one", "two")
	for _, name := range []string{"one", "two"} {
		cli.run(t, 0, "start", name)
		cli.probe(t, name, name, name)
	}

	cli.probe(t, "one", "one")
	cli.run(t, 0, "stop", "one", "--force")
	cli.probe(t, "two", "two")
	cli.run(t, 0, "start", "one")
	cli.probe(t, "one", "restarted", "restarted")
	cli.probe(t, "two", "two")
}

func TestGuestRepair(t *testing.T) {
	t.Parallel()

	cli := lifecycle(t)
	cli.add(t, "broken", repairImage(t, cli.root))

	if diag := cli.run(t, 1, "start", "broken"); !strings.Contains(diag, "repair") {
		t.Fatalf("expected repair diagnostic, got %q", diag)
	}

	cli.run(t, 1, execCommand, "broken", "--", "/missing")
	cli.probe(t, "broken", "repaired", "repaired")
	cli.run(t, 0, "stop", "broken")
}

// Use the fixture probe with a missing entrypoint and unprivileged workload user.
func repairImage(t *testing.T, root string) string {
	t.Helper()

	probe, err := os.ReadFile(root + probePath)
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

	blob := func(kind string, data []byte) string {
		sum := sha256.Sum256(data)
		write(t, layout, fmt.Sprintf("blobs/sha256/%x", sum), data)

		return fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.%s","digest":"sha256:%x","size":%d}`, kind, sum, len(data))
	}
	payload := blob("layer.v1.tar", layer.Bytes())
	settings := blob("config.v1+json", fmt.Appendf(nil, `{"os":"linux","architecture":%q,
		"config":{"Entrypoint":["/missing"],"User":"123:123","WorkingDir":"/run"},
		"rootfs":{"type":"layers","diff_ids":["sha256:%x"]}}`, runtime.GOARCH, sha256.Sum256(layer.Bytes())))
	manifest := blob("manifest.v1+json", fmt.Appendf(nil, `{"schemaVersion":2,"config":%s,"layers":[%s]}`, settings, payload))
	write(t, layout, "index.json", fmt.Appendf(nil, `{"schemaVersion":2,"manifests":[%s]}`, manifest))

	if err := layout.Close(); err != nil {
		t.Fatal(err)
	}

	path := root + "/broken.tar"
	if err := os.WriteFile(path, archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}
