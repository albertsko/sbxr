package e2e

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/albertsko/sbxr/internal/host/cli"
	host "github.com/albertsko/sbxr/internal/host/runtime"
)

const quickstartVM = "dev"

func TestQuickstart(t *testing.T) {
	binary, image := os.Getenv("SBXR_E2E_BINARY"), os.Getenv("SBXR_E2E_DOCKER_IMAGE")
	if binary == "" || image == "" {
		t.Skip("set SBXR_E2E_BINARY and SBXR_E2E_DOCKER_IMAGE for the local quickstart")
	}

	root := t.TempDir()
	cmd := lifecycleCLI{binary: binary, env: sandbox(t, root), root: root}
	cmd.run(t, 0, "doctor")

	// Keep this test sequential. The CLI reads process settings and the registry client's default transport.
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("XDG_RUNTIME_DIR", root)
	t.Setenv("DOCKER_CONFIG", filepath.Join(root, ".docker"))
	t.Setenv("REGISTRY_AUTH_FILE", filepath.Join(root, "auth.json"))

	// Only add runs in the test process. The supplied binary reads the installed VM and boots it.
	digest := addDefaultImage(t, image)
	cmd.cleanup(t, quickstartVM)

	if want := os.Getenv("SBXR_E2E_DOCKER_DIGEST"); want != "" && digest != want {
		t.Fatalf("installed %s, expected candidate %s", digest, want)
	}

	var status struct {
		Source, Digest, Disk, State string
	}

	if err := json.Unmarshal([]byte(cmd.run(t, 0, "status", "--json")), &status); err != nil {
		t.Fatal(err)
	}

	if status.Source != "registry:ghcr.io/albertsko/sbxr-docker:latest" || status.Digest != digest ||
		status.Disk != "64GiB" || status.State != "stopped" {
		t.Fatalf("installed VM: %+v, want default image at %s on a stopped 64GiB disk", status, digest)
	}

	var settings struct {
		Docker     bool   `json:"docker"`
		DockerHost string `json:"docker_host"`
	}

	if err := json.Unmarshal([]byte(cmd.run(t, 0, configCommand, "--json")), &settings); err != nil {
		t.Fatal(err)
	}

	if !settings.Docker || settings.DockerHost != "unix://"+host.DockerPath(filepath.Join(root, "state", "sbxr"), quickstartVM) {
		t.Fatalf("default Docker relay: %+v", settings)
	}

	cmd.run(t, 0, configCommand, "--egress", "none")

	for boot := range 2 {
		if err := os.RemoveAll(filepath.Join(root, "cache")); err != nil {
			t.Fatal(err)
		}

		cmd.run(t, 0, startCommand)
		checkServices(t, cmd)

		release := cmd.run(t, 0, execCommand, "--", "cat", "/etc/os-release")
		if !strings.Contains(release, "ID=ubuntu\n") || !strings.Contains(release, `VERSION_ID="26.04"`) {
			t.Fatalf("unexpected guest: %s", release)
		}

		if boot == 0 {
			inventory := os.Getenv("SBXR_E2E_DOCKER_INVENTORY")
			if inventory != "" {
				want, err := os.ReadFile(inventory)
				if err != nil {
					t.Fatal(err)
				}

				if got := cmd.run(t, 0, execCommand, "--", "cat", "/usr/share/sbxr-packages.tsv"); got != string(want) {
					t.Fatal("guest package inventory differs from the image build")
				}

				const query = `dpkg-query -W -f='${db:Status-Status}\t${Package}\t${Architecture}\t${Version}\n' |
awk -F '\t' '$1 == "installed" {print $2 "\t" $3 "\t" $4}' | LC_ALL=C sort`
				if got := cmd.run(t, 0, execCommand, "--", "bash", "-o", "pipefail", "-c", query); got != string(want) {
					t.Fatal("installed guest packages differ from the image build")
				}
			}

			cmd.run(t, 0, execCommand, "--", "touch", "/quickstart")
		}

		cmd.run(t, 0, execCommand, "--", "test", "-f", "/quickstart")
		cmd.run(t, 0, "stop")
	}
}

type localRegistry struct{ server *httptest.Server }

func (r localRegistry) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != "ghcr.io" {
		return nil, fmt.Errorf("unexpected registry URL: %s", req.URL)
	}

	local := req.Clone(req.Context())
	local.URL.Host = r.server.Listener.Addr().String()

	resp, err := r.server.Client().Transport.RoundTrip(local)
	if err != nil {
		return nil, fmt.Errorf("local registry: %w", err)
	}

	return resp, nil
}

func addDefaultImage(t *testing.T, image string) string {
	t.Helper()

	server, digest := serveImage(t, image, os.Getenv("SBXR_E2E_INDEX"))
	defer server.Close()

	previous := remote.DefaultTransport
	remote.DefaultTransport = localRegistry{server}

	defer func() { remote.DefaultTransport = previous }()

	var out, diag bytes.Buffer

	if code := cli.Run(t.Context(), "test", host.Run, []string{"add", quickstartVM}, nil, &out, &diag); code != 0 {
		t.Fatalf("in-process add dev: exit %d: %s", code, diag.String())
	}

	if !strings.Contains(out.String(), digest) {
		t.Fatalf("add did not report %s: %s", digest, out.String())
	}

	t.Logf("in-process CLI: %s", out.String())

	return digest
}

func serveImage(t *testing.T, path, indexPath string) (*httptest.Server, string) {
	t.Helper()

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = file.Close() })

	// Keep large layers in the OCI tar. Each request gets an independent reader.
	entries := make(map[string]*io.SectionReader)
	reader := tar.NewReader(file)

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		offset, err := file.Seek(0, io.SeekCurrent)
		if err != nil {
			t.Fatal(err)
		}

		entries[header.Name] = io.NewSectionReader(file, offset, header.Size)
	}

	index := entries["index.json"]
	if index == nil {
		t.Fatal("expected an OCI archive with index.json")
	}

	var manifest v1.IndexManifest
	if err := json.NewDecoder(index).Decode(&manifest); err != nil {
		t.Fatal(err)
	}

	if len(manifest.Manifests) != 1 || !manifest.Manifests[0].MediaType.IsImage() {
		t.Fatal("expected a single native image manifest")
	}

	child := manifest.Manifests[0]
	if indexPath != "" {
		index = rehearsalIndex(t, indexPath, child)
	}

	const repo = "/v2/albertsko/sbxr-docker/"

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var entry *io.SectionReader

		switch req.URL.Path {
		case "/v2/":
			return
		case repo + "manifests/latest":
			w.Header().Set("Content-Type", string(types.OCIImageIndex))

			entry = index
		case repo + "manifests/" + child.Digest.String():
			w.Header().Set("Content-Type", string(child.MediaType))
			entry = entries["blobs/sha256/"+child.Digest.Hex]
		default:
			if hash, ok := strings.CutPrefix(req.URL.Path, repo+"blobs/sha256:"); ok {
				entry = entries["blobs/sha256/"+hash]
			}
		}

		if entry == nil {
			http.NotFound(w, req)

			return
		}

		_, _ = io.Copy(w, io.NewSectionReader(entry, 0, entry.Size()))
	}))

	return server, child.Digest.String()
}
