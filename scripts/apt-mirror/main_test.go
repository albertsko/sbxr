package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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

	return &mirror{snapshot: "20261115T000000Z", arch: "amd64", cache: root, client: newClient()}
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
	key := sha256.Sum256([]byte(m.snapshot + "/" + m.arch + "/" + rel))
	if err := m.cache.WriteFile(fmt.Sprintf("%x", key), []byte("wrong bytes"), 0o600); err != nil {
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
