//go:build quickstart

package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/quickstart"
	"github.com/albertsko/sbxr/e2e/internal/registry"
	"github.com/albertsko/sbxr/e2e/internal/testnet"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/crane"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// TestQuickstart serves the cached images and the real DNS and HTTPS fixtures.
//
//nolint:paralleltest // The production service label and fixture HTTPS port are exclusive host resources.
func TestQuickstart(t *testing.T) {
	prefix := os.Getenv("QUICKSTART_PREFIX")
	if !filepath.IsAbs(prefix) {
		t.Fatal("run through tasks/test-quickstart with a verified archive")
	}

	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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

		tag := fields[1]
		if fields[0] == "docker.io/curlimages/curl" {
			image, err = mutate.AppendLayers(image, quickstartCALayer(t, network.CAPEM))
			if err != nil {
				t.Fatal(err)
			}

			tag += "-quickstart"
		}

		destination := fmt.Sprintf("%s/%s:%s", addr, strings.TrimPrefix(fields[0], "docker.io/"), tag)
		options := []crane.Option{crane.Insecure, crane.WithAuth(authn.Anonymous), crane.WithContext(ctx)}
		if err := crane.Push(image, destination, options...); err != nil {
			t.Fatal(err)
		}
	}

	markdown, err := os.ReadFile("../docs/quickstart.md")
	if err != nil {
		t.Fatal(err)
	}
	steps, err := quickstart.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	env := quickstart.Env{
		Prefix: prefix, Cache: os.Getenv("QUICKSTART_CACHE"), ArtifactDir: "../artifacts/quickstart",
		Mirror: addr, DNS: network.Addresses.DNS,
	}
	if err := quickstart.Run(ctx, steps, env); err != nil {
		t.Fatal(err)
	}
}

func quickstartCALayer(t *testing.T, ca []byte) v1.Layer {
	t.Helper()

	var archive bytes.Buffer

	writer := tar.NewWriter(&archive)

	// The curl image runs as an unprivileged user.
	if err := writer.WriteHeader(
		&tar.Header{Name: "quickstart-ca.pem", Mode: 0o444, Size: int64(len(ca))},
	); err != nil {
		t.Fatal(err)
	}

	if _, err := writer.Write(ca); err != nil {
		t.Fatal(err)
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(archive.Bytes())), nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return layer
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
