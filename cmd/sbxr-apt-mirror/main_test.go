package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func testMirror(t *testing.T) *mirror {
	t.Helper()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = root.Close() })

	return &mirror{
		logger:   slog.New(slog.NewTextHandler(t.Output(), nil)),
		snapshot: "20261115T000000Z",
		arch:     "amd64",
		cache:    root,
		client:   newClient(),
	}
}

func TestInvalidPaths(t *testing.T) {
	t.Parallel()
	m := testMirror(t)

	for _, target := range []string{
		"/ubuntu/other/dists/jammy/InRelease", "/ubuntu/20261115T000000Z/other/file",
		"/ubuntu/20261115T000000Z/pool/%2e%2e/InRelease", "/ubuntu/20261115T000000Z/pool//example.com/deb",
		"/ubuntu/20261115T000000Z/dists/jammy/InRelease?upstream=elsewhere",
	} {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))

		if w.Code != http.StatusNotFound {
			t.Errorf("%q: got status %d", target, w.Code)
		}
	}
}

func TestProxyAuthority(t *testing.T) {
	t.Parallel()

	m := testMirror(t)
	if err := m.cache.Mkdir("dists", 0o700); err != nil {
		t.Fatal(err)
	}

	if err := m.cache.WriteFile("dists/Release", []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		target string
		status int
	}{
		{"http://127.0.0.1:18765/ubuntu/" + m.snapshot + "/dists/Release", http.StatusOK},
		{"http://localhost:18765/ubuntu/" + m.snapshot + "/dists/Release", http.StatusOK},
		{"http://user@localhost:18765/ubuntu/" + m.snapshot + "/dists/Release", http.StatusNotFound},
		{"https://localhost:18765/ubuntu/" + m.snapshot + "/dists/Release", http.StatusNotFound},
		{"http://localhost:12345/ubuntu/" + m.snapshot + "/dists/Release", http.StatusNotFound},
		{"http://archive.ubuntu.com/ubuntu/" + m.snapshot + "/dists/Release", http.StatusNotFound},
		{"http://localhost:18765/ubuntu/other/dists/Release", http.StatusNotFound},
		{"http://localhost:18765/ubuntu/" + m.snapshot + "/pool/%2e%2e/dists/Release", http.StatusNotFound},
	} {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.target, nil))

		if w.Code != tc.status {
			t.Errorf("%s: got status %d, want %d", tc.target, w.Code, tc.status)
		}
	}
}

func TestDynamicListeners(t *testing.T) {
	t.Parallel()

	addresses := make([]string, 0, 2)

	for range 2 {
		filename := filepath.Join(t.TempDir(), "address")

		l, err := listen(t.Context(), filename)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = l.Close() })

		data, err := os.ReadFile(filename)
		if err != nil {
			t.Fatal(err)
		}

		published := strings.TrimSpace(string(data))
		if published != l.Addr().String() || !strings.HasPrefix(published, "127.0.0.1:") ||
			slices.Contains(addresses, published) {
			t.Fatalf("unexpected published address: %s", published)
		}

		addresses = append(addresses, published)
	}
}

type recorder struct {
	hosts []string
}

func (rt *recorder) RoundTrip(r *http.Request) (*http.Response, error) {
	// Retries can repeat a source and its redirect before the body completes.
	if !slices.Contains(rt.hosts, r.URL.Host) {
		rt.hosts = append(rt.hosts, r.URL.Host)
	}

	return http.DefaultTransport.RoundTrip(r) //nolint:wrapcheck // Transparent recording transport.
}

// TestUbuntu uses actual repositories, including a superseded Jammy git package.
func TestUbuntu(t *testing.T) {
	t.Parallel()

	if os.Getenv("APT_MIRROR_LIVE") != "1" {
		t.Skip("set APT_MIRROR_LIVE=1 for real Ubuntu requests")
	}

	m := testMirror(t)
	rt := new(recorder)
	m.client.Transport = rt

	const (
		snapshot  = "snapshot.ubuntu.com"
		archive   = "archive.ubuntu.com"
		launchpad = "launchpad.net"
		librarian = "launchpadlibrarian.net"
	)
	for _, tc := range []struct {
		path           string
		block, missing bool
		hosts          []string
	}{
		{"dists/jammy/InRelease", true, false, []string{snapshot}},
		{"dists/jammy/InRelease", true, false, nil},
		{"pool/main/h/hello/hello_2.10-2ubuntu4_amd64.deb", false, false, []string{snapshot}},
		{"pool/main/h/hello/hello_2.10-2ubuntu4_amd64.deb", true, false, []string{archive}},
		{"pool/main/g/git/git_2.34.1-1ubuntu1.4_amd64.deb", true, false, []string{archive, launchpad, librarian}},
		{"pool/main/h/hello/no-such-package_0_amd64.deb", true, true, []string{archive, launchpad}},
	} {
		rt.hosts = nil
		m.blockPool = tc.block

		f, err := m.file(t.Context(), tc.path)
		switch {
		case tc.missing:
			if !errors.Is(err, errMissing) {
				t.Errorf("%s: got %v, want not found", tc.path, err)
			}
		case err != nil:
			t.Error(err)
		default:
			var magic [8]byte

			_, err := io.ReadFull(f, magic[:])
			_ = f.Close()

			if err != nil || (strings.HasPrefix(tc.path, "pool/") && string(magic[:]) != "!<arch>\n") {
				t.Errorf("%s: unexpected payload %q: %v", tc.path, magic, err)
			}
		}

		if !slices.Equal(rt.hosts, tc.hosts) {
			t.Errorf("%s: got hosts %v, want %v", tc.path, rt.hosts, tc.hosts)
		}
	}
}

func TestAptRejectsWrongBytes(t *testing.T) {
	t.Parallel()

	const helper = "/usr/lib/apt/apt-helper"
	if _, err := os.Stat(helper); errors.Is(err, os.ErrNotExist) {
		t.Skip("requires Linux apt-helper")
	}

	m := testMirror(t)

	const rel = "dists/jammy/InRelease"
	// Simulate corruption on disk, then ask apt's own downloader to check the expected hash.
	if err := m.cache.MkdirAll(path.Dir(rel), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := m.cache.WriteFile(rel, []byte("wrong bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(m)
	t.Cleanup(server.Close)
	cmd := exec.CommandContext(t.Context(), helper, "download-file", server.URL+"/ubuntu/"+m.snapshot+"/"+rel,
		filepath.Join(t.TempDir(), "index"), fmt.Sprintf("SHA256:%x", sha256.Sum256([]byte("correct bytes"))))

	out, err := cmd.CombinedOutput()
	if err == nil || !bytes.Contains(out, []byte("Hash Sum mismatch")) {
		t.Fatalf("apt-helper: %v: %s", err, out)
	}
}

func TestIndexCache(t *testing.T) {
	t.Parallel()
	m := testMirror(t)

	const (
		rel     = "dists/jammy/main/binary-arm64/by-hash/SHA256/abcd"
		content = "sample index\n"
	)

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ubuntu/"+m.snapshot+"/"+rel {
			w.Header().Set("Content-Length", "100")
		}

		_, _ = io.WriteString(w, content)
	}))
	t.Cleanup(upstream.Close)
	m.client.Transport = upstream.Client().Transport
	transport := m.client.Transport.(*http.Transport)
	transport.TLSClientConfig.ServerName = "example.com"
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer

		return d.DialContext(ctx, network, upstream.Listener.Addr().String())
	}

	// A truncated response must never appear at the final cache path.
	const partial = "dists/jammy/partial"
	if _, err := m.file(t.Context(), partial); err == nil {
		t.Fatal("accepted truncated response")
	}

	if _, err := m.cache.Stat(partial); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("truncated response left cache entry: %v", err)
	}

	// The second request must work without the upstream service.
	for range 2 {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ubuntu/"+m.snapshot+"/"+rel, nil))

		if w.Code != http.StatusOK || w.Body.String() != content {
			t.Fatalf("mirror returned %d: %q", w.Code, w.Body.Bytes())
		}

		upstream.Close()
	}

	raw, err := m.cache.ReadFile(rel)
	if err != nil || string(raw) != content {
		t.Fatalf("raw cache at %s: %q, %v", rel, raw, err)
	}
}
