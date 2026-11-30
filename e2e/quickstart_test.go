//go:build quickstart

package e2e

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/registry"
	"github.com/albertsko/sbxr/e2e/internal/testnet"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/crane"
)

// TestQuickstart serves the cached images and the real DNS and HTTPS fixtures.
//
//nolint:paralleltest // The production service label and fixture HTTPS port are exclusive host resources.
func TestQuickstart(t *testing.T) {
	prefix := os.Getenv("QUICKSTART_PREFIX")
	if !filepath.IsAbs(prefix) {
		t.Fatal("run through tasks/test-quickstart with a verified archive")
	}

	ctx := t.Context()

	ip, err := testnet.PhysicalHostIP(ctx)
	if err != nil {
		t.Fatal(err)
	}

	network, err := testnet.Start(ctx, ip)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := network.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}

	server := registry.Start(listener)

	t.Cleanup(func() {
		if err := server.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})

	ca := filepath.Join(prefix, "fixture.pem")
	if err := os.WriteFile(ca, network.CAPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	lock, err := os.ReadFile("quickstart/images.lock")
	if err != nil {
		t.Fatal(err)
	}

	addr := listener.Addr().String()

	for line := range strings.Lines(string(lock)) {
		if strings.HasPrefix(line, "#") {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) != 4 {
			t.Fatalf("invalid fixture lock: %q", line)
		}

		digest := fields[2]
		if runtime.GOARCH == "arm64" {
			digest = fields[3]
		}

		archive := filepath.Join(os.Getenv("QUICKSTART_CACHE"), strings.TrimPrefix(digest, "sha256:")+".tar")
		verifyQuickstartImage(t, archive)

		image, err := crane.Load(archive)
		if err != nil {
			t.Fatal(err)
		}

		destination := fmt.Sprintf("%s/%s:%s", addr, strings.TrimPrefix(fields[0], "docker.io/"), fields[1])
		if err := crane.Push(image, destination, crane.Insecure, crane.WithAuth(authn.Anonymous), crane.WithContext(ctx)); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.CommandContext(ctx, "uv", "run", "--offline", "--no-python-downloads", "--no-project", "python", "quickstart/run.py", addr, network.Addresses.DNS)

	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}

func verifyQuickstartImage(t *testing.T, path string) {
	t.Helper()

	expected, err := os.ReadFile(path + ".sha256")
	if err != nil {
		t.Fatalf("read image checksum (run prepare first): %v", err)
	}

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}

	if fmt.Sprintf("%x", hash.Sum(nil)) != strings.TrimSpace(string(expected)) {
		t.Fatalf("cached image checksum mismatch: %s", path)
	}
}
