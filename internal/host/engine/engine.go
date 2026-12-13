// Package engine reads images from local container engines without pulling.
package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/albertsko/sbxr/internal/host/image"
)

// ErrMissing permits trying the next source.
var ErrMissing = errors.New("engine or image not found")

const (
	docker = "docker"
	podman = "podman"
)

// Open verifies a local image save stream. The caller owns the returned archive.
func Open(ctx context.Context, kind, ref string, limit int64) (*image.Archive, error) {
	if kind != docker && kind != podman {
		return nil, fmt.Errorf("unknown engine %q", kind)
	}

	path, err := exec.LookPath(kind)
	if errors.Is(err, exec.ErrNotFound) {
		// LookPath also reports ErrNotFound for an inaccessible executable.
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			_, statErr := os.Stat(filepath.Join(dir, kind)) //nolint:gosec // Check the same PATH entries as LookPath for the two allowed names.
			if statErr == nil {
				return nil, fmt.Errorf("%s is not executable", kind)
			}

			if !errors.Is(statErr, os.ErrNotExist) {
				return nil, fmt.Errorf("locate %s: %w", kind, statErr)
			}
		}

		return nil, fmt.Errorf("%s: %w", kind, ErrMissing)
	}

	if err != nil {
		return nil, fmt.Errorf("locate %s: %w", kind, err)
	}

	args, err := localArgs(ctx, kind, path)
	if err != nil {
		return nil, err
	}

	probe := "inspect"
	if kind == podman {
		probe = "exists"
	}

	command := func(action string) *exec.Cmd {
		return exec.CommandContext(ctx, path, append(args, "image", action, "--", ref)...) //nolint:gosec // Only the two allowed engines run. The reference follows --.
	}

	var diag diagnostics

	check := command(probe)
	check.Stderr = &diag

	if err := check.Run(); err != nil {
		if ctx.Err() == nil && check.ProcessState != nil && check.ProcessState.ExitCode() == 1 && missing(kind, ref, diag) {
			return nil, fmt.Errorf("%s image %q: %w", kind, ref, ErrMissing)
		}

		return nil, fmt.Errorf("%s image %s: %w: %s", kind, probe, errors.Join(ctx.Err(), err), diag)
	}

	return save(ctx, command("save"), limit)
}

// Pin both commands to the inspected socket even if the current context changes.
func localArgs(ctx context.Context, kind, path string) ([]string, error) {
	if kind == podman {
		if os.Getenv("CONTAINER_CONNECTION") != "" {
			return nil, errors.New("named Podman connections are not local sockets")
		}

		host := os.Getenv("CONTAINER_HOST")
		if host == "" && runtime.GOOS != "darwin" {
			return []string{"--remote=false"}, nil
		}

		if host == "" {
			out, err := exec.CommandContext(ctx, path, "machine", "inspect", "--format", "{{.ConnectionInfo.PodmanSocket.Path}}").Output()
			if err != nil {
				return nil, fmt.Errorf("inspect local Podman machine: %w", err)
			}

			host = "unix://" + strings.TrimSpace(string(out))
		}

		return socket("--url", host)
	}

	host := os.Getenv("DOCKER_HOST")
	if host == "" || os.Getenv("DOCKER_CONTEXT") != "" {
		out, err := exec.CommandContext(ctx, path, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
		if err != nil {
			return nil, fmt.Errorf("inspect Docker context: %w", err)
		}

		host = strings.TrimSpace(string(out))
	}

	return socket("--host", host)
}

func socket(flag, host string) ([]string, error) {
	if !strings.HasPrefix(host, "unix:///") || strings.ContainsAny(host, "\r\n") {
		return nil, errors.New("local engine requires a Unix socket")
	}

	return []string{flag, host}, nil
}

func missing(kind, ref string, diag diagnostics) bool {
	text := strings.TrimSpace(string(diag))
	if kind == podman {
		return text == "" // image exists returns 1 for absence and 125 for errors.
	}

	return text == "Error response from daemon: No such image: "+ref || text == "Error: No such image: "+ref
}

func save(ctx context.Context, cmd *exec.Cmd, limit int64) (*image.Archive, error) {
	var diag diagnostics

	cmd.Stderr = &diag

	stream, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("open image save pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start image save: %w", err)
	}

	a, readErr := image.OpenArchive(stream, limit)
	if readErr != nil {
		_ = cmd.Process.Kill() // Verification may stop before the writer finishes.
	}

	if err := cmd.Wait(); err != nil {
		if a != nil {
			readErr = a.Close()
		}

		return nil, errors.Join(ctx.Err(), readErr, fmt.Errorf("image save: %w: %s", err, diag))
	}

	if readErr != nil {
		return nil, fmt.Errorf("verify image save: %w", readErr)
	}

	return a, nil
}

type diagnostics string

func (d *diagnostics) Write(p []byte) (int, error) {
	*d += diagnostics(p[:min(len(p), 4096-len(*d))])

	return len(p), nil
}
