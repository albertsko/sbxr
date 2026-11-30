//go:build vm

package guestproxytest

import (
	"archive/tar"
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/guest/dockerproxy"       //nolint:depguard // This real-VM component gate exercises the guest Docker proxy.
	"github.com/albertsko/sbxr/internal/guest/dockerproxy/trust" //nolint:depguard // This real-VM component gate exercises the guest Docker proxy.
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	debianRootPath = "/etc/ssl/certs/ca-certificates.crt"
	fedoraRootPath = "/etc/pki/tls/certs/ca-bundle.crt"
)

func TestImageSourceRealVM(t *testing.T) { //nolint:paralleltest // One VM test owns host virtualization resources.
	environment := loadVMEnvironment(t)
	workDir := shortVMDirectory(t)
	hostSocket := filepath.Join(workDir, guestapi.HostSocketName)

	hostAPI := newTestHostAPI(t, hostSocket)
	hostAPI.start(t.Context())

	vm := startProxyVM(t, environment, workDir, hostSocket)

	info := waitForProxyGuest(t, vm)
	if !info.DockerReady {
		t.Fatalf("guest reports Docker is not ready: %#v", info)
	}

	relaySocket := filepath.Join(workDir, "endpoint.sock")
	startTestDockerRelay(t, relaySocket, vm.dockerSocket)

	docker := testDockerCommand{t: t, path: requiredExecutable(t, "docker"), socket: relaySocket}
	importImageSourceFixture(t, docker)

	beforeVolumes := sortedFields(docker.run(nil, "volume", "ls", "--quiet"))
	// The image reader intentionally closes archive responses after the first tar entry.
	// Give it the mapped socket directly so its cancellation reaches the guest, not a second stream copier.
	source := dockerproxy.NewImageSource(vm.dockerSocket)
	t.Cleanup(source.Close)

	image, err := source.Inspect(t.Context(), "sbxr-image-source:vm")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(image.ID, "sha256:") || !slices.Contains(image.Env, "IMAGE_EMPTY=") {
		t.Fatalf("image metadata = %#v", image)
	}

	roots, found, err := source.Roots(t.Context(), image.ID, []string{
		"/missing.pem",
		debianRootPath,
		fedoraRootPath,
	})
	if err != nil {
		t.Fatal(err)
	}

	if !found || string(roots) != "SBXR_IMAGE_ROOT\n" {
		t.Fatalf("roots = %q, found %t", roots, found)
	}

	roots, found, err = source.Roots(t.Context(), image.ID, []string{"/etc/ssl/cert.pem"})
	if err != nil {
		t.Fatal(err)
	}

	if !found || string(roots) != "SBXR_IMAGE_ROOT\n" {
		t.Fatalf("relative symlink roots = %q, found %t", roots, found)
	}

	if _, _, err := source.Roots(t.Context(), image.ID, []string{"/roots/large.pem"}); err == nil ||
		!strings.Contains(err.Error(), "image trust root exceeds 4194304 bytes") {
		t.Fatalf("oversized root: want size rejection, got %v", err)
	}

	if _, _, err := source.Roots(
		t.Context(),
		image.ID,
		[]string{"/etc/ssl/certs/escape.pem"},
	); err == nil {
		t.Fatal("escaping symlink succeeded")
	}

	roots, found, err = source.Roots(t.Context(), image.ID, []string{"/missing.pem"})
	if err != nil {
		t.Fatal(err)
	}

	if found || roots != nil {
		t.Fatalf("missing roots = %q, found %t", roots, found)
	}

	testRealImageRoots(t, docker, source)

	if afterVolumes := sortedFields(docker.run(nil, "volume", "ls", "--quiet")); !slices.Equal(
		afterVolumes,
		beforeVolumes,
	) {
		t.Fatalf("volumes after probes = %#v, want %#v", afterVolumes, beforeVolumes)
	}

	if probes := strings.TrimSpace(docker.run(
		nil,
		"container",
		"ls",
		"--all",
		"--quiet",
		"--filter",
		"label=dev.sbxr.image-root-probe=true",
	)); probes != "" {
		t.Fatalf("probe containers remain: %s", probes)
	}

	shutdownProxyVM(t, vm)
	hostAPI.stop()

	if err := hostAPI.wait(); err != nil {
		t.Fatal(err)
	}
}

func testRealImageRoots(t *testing.T, docker testDockerCommand, source *dockerproxy.ImageSource) {
	t.Helper()

	archiveDir := os.Getenv("SBXR_TRUST_IMAGE_DIR")
	if archiveDir == "" {
		t.Fatal("SBXR_TRUST_IMAGE_DIR must name the directory containing pinned trust image archives")
	}

	tests := []struct {
		name      string
		archive   string
		candidate string
		wantFound bool
	}{
		{
			name:      "Debian",
			archive:   "debian.tar",
			candidate: "",
			wantFound: false,
		},
		{
			name:      "Alpine",
			archive:   "alpine.tar",
			candidate: debianRootPath,
			wantFound: true,
		},
		{
			name:      "Fedora",
			archive:   "fedora.tar",
			candidate: fedoraRootPath,
			wantFound: true,
		},
		{
			name:      "distroless",
			archive:   "distroless.tar",
			candidate: debianRootPath,
			wantFound: true,
		},
	}

	candidates := []string{
		debianRootPath,
		fedoraRootPath,
		"/etc/ssl/ca-bundle.pem",
		"/etc/pki/tls/cacert.pem",
		"/etc/ssl/cert.pem",
	}

	var (
		alpineRoots     []byte
		debianImage     string
		distrolessRoots []byte
	)

	for _, test := range tests {
		imageReference := loadImageSourceArchive(t, docker, filepath.Join(archiveDir, test.archive))
		if test.name == "Debian" {
			debianImage = imageReference
		}

		t.Run(test.name, func(t *testing.T) {
			image, err := source.Inspect(t.Context(), imageReference)
			if err != nil {
				t.Fatal(err)
			}

			roots, found, err := source.Roots(t.Context(), image.ID, candidates)
			if err != nil {
				t.Fatal(err)
			}

			if found != test.wantFound {
				t.Fatalf("ordered roots found = %t, want %t", found, test.wantFound)
			}

			if !found {
				return
			}

			if !bytes.Contains(roots, []byte("BEGIN CERTIFICATE")) {
				t.Fatalf("candidate %s returned found=%t, %d bytes", test.candidate, found, len(roots))
			}

			selected, found, err := source.Roots(t.Context(), image.ID, []string{test.candidate})
			if err != nil {
				t.Fatal(err)
			}

			if !found || !bytes.Equal(selected, roots) {
				t.Fatalf("ordered selection did not choose %s", test.candidate)
			}

			switch test.name {
			case "Alpine":
				alpineRoots = slices.Clone(roots)
			case "distroless":
				distrolessRoots = slices.Clone(roots)
			}
		})
	}

	manager, err := trust.New(trust.Options{
		StateDir:   t.TempDir(),
		MozillaPEM: alpineRoots,
		Inspect:    source.Inspect,
		Roots:      source.Roots,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = manager.Close() })

	if _, err := manager.Update(t.Context(), trust.Snapshot{
		Generation: 1,
		CAPEM:      distrolessRoots,
		Inject:     true,
	}); err != nil {
		t.Fatal(err)
	}

	createBody, err := json.Marshal(struct {
		Image string `json:"Image"`
	}{Image: debianImage})
	if err != nil {
		t.Fatal(err)
	}

	prepared, err := manager.Prepare(t.Context(), createBody)
	if err != nil {
		t.Fatalf("prepare Debian fallback bundle: %v", err)
	}

	if prepared.Token == "" {
		t.Fatal("Debian fallback preparation returned no bundle token")
	}

	var rewritten struct {
		Image      string `json:"Image"`
		HostConfig struct {
			Binds []string `json:"Binds"`
		} `json:"HostConfig"`
	}
	if err := json.Unmarshal(prepared.Body, &rewritten); err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(rewritten.Image, "sha256:") {
		t.Fatalf("fallback image = %q, want immutable ID", rewritten.Image)
	}

	if len(rewritten.HostConfig.Binds) != 1 {
		t.Fatalf("fallback binds = %#v, want one trust bind", rewritten.HostConfig.Binds)
	}

	sourcePath, found := strings.CutSuffix(rewritten.HostConfig.Binds[0], ":/run/sbxr:ro")
	if !found {
		t.Fatalf("fallback trust bind = %q", rewritten.HostConfig.Binds[0])
	}

	bundle, err := os.ReadFile(filepath.Join(sourcePath, "ca-bundle.pem"))
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(bundle, append(withTrailingNewline(alpineRoots), withTrailingNewline(distrolessRoots)...)) {
		t.Fatal("fallback bundle does not contain the pinned roots followed by the VM CA")
	}

	if err := manager.Abort(t.Context(), prepared.Token); err != nil {
		t.Fatal(err)
	}
}

func loadImageSourceArchive(t *testing.T, docker testDockerCommand, path string) string {
	t.Helper()

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()

	output := docker.run(file, "image", "load")
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if reference, ok := strings.CutPrefix(line, "Loaded image: "); ok {
			return reference
		}

		if reference, ok := strings.CutPrefix(line, "Loaded image ID: "); ok {
			return reference
		}
	}

	t.Fatalf("docker image load returned no image reference:\n%s", output)

	return ""
}

func importImageSourceFixture(t *testing.T, docker testDockerCommand) {
	t.Helper()

	var rootFS bytes.Buffer

	archive := tar.NewWriter(&rootFS)
	writeImageSourceTarEntry(t, archive, tar.Header{Name: "etc", Mode: 0o755, Typeflag: tar.TypeDir}, nil)
	writeImageSourceTarEntry(t, archive, tar.Header{Name: "etc/ssl", Mode: 0o755, Typeflag: tar.TypeDir}, nil)
	writeImageSourceTarEntry(
		t,
		archive,
		tar.Header{Name: "etc/ssl/certs", Mode: 0o755, Typeflag: tar.TypeDir},
		nil,
	)
	writeImageSourceTarEntry(t, archive, tar.Header{Name: "etc/pki", Mode: 0o755, Typeflag: tar.TypeDir}, nil)
	writeImageSourceTarEntry(t, archive, tar.Header{Name: "etc/pki/tls", Mode: 0o755, Typeflag: tar.TypeDir}, nil)
	writeImageSourceTarEntry(
		t,
		archive,
		tar.Header{Name: "etc/pki/tls/certs", Mode: 0o755, Typeflag: tar.TypeDir},
		nil,
	)
	writeImageSourceTarEntry(t, archive, tar.Header{Name: "roots", Mode: 0o755, Typeflag: tar.TypeDir}, nil)
	writeImageSourceTarEntry(
		t,
		archive,
		tar.Header{Name: "roots/real.pem", Mode: 0o644, Typeflag: tar.TypeReg},
		[]byte("SBXR_IMAGE_ROOT\n"),
	)
	writeImageSourceTarEntry(
		t,
		archive,
		tar.Header{Name: "etc/pki/tls/certs/ca-bundle.crt", Mode: 0o644, Typeflag: tar.TypeReg},
		[]byte("LOWER_PRIORITY_ROOT\n"),
	)
	writeImageSourceTarEntry(
		t,
		archive,
		tar.Header{Name: "roots/large.pem", Mode: 0o644, Typeflag: tar.TypeReg},
		make([]byte, (4<<20)+1),
	)
	writeImageSourceTarEntry(t, archive, tar.Header{
		Name:     "etc/ssl/certs/ca-certificates.crt",
		Mode:     0o777,
		Typeflag: tar.TypeSymlink,
		Linkname: "/roots/real.pem",
	}, nil)
	writeImageSourceTarEntry(t, archive, tar.Header{
		Name:     "etc/ssl/cert.pem",
		Mode:     0o777,
		Typeflag: tar.TypeSymlink,
		Linkname: "../../roots/real.pem",
	}, nil)
	writeImageSourceTarEntry(t, archive, tar.Header{
		Name:     "etc/ssl/certs/escape.pem",
		Mode:     0o777,
		Typeflag: tar.TypeSymlink,
		Linkname: "../../../../../../etc/passwd",
	}, nil)

	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}

	docker.run(
		bytes.NewReader(rootFS.Bytes()),
		"image",
		"import",
		"--change",
		`VOLUME ["/etc/ssl/certs"]`,
		"--change",
		"ENV IMAGE_EMPTY=",
		"-",
		"sbxr-image-source:vm",
	)
}

func writeImageSourceTarEntry(
	t *testing.T,
	archive *tar.Writer,
	header tar.Header,
	content []byte,
) {
	t.Helper()

	header.Size = int64(len(content))
	if err := archive.WriteHeader(&header); err != nil {
		t.Fatal(err)
	}

	if _, err := archive.Write(content); err != nil {
		t.Fatal(err)
	}
}

func sortedFields(value string) []string {
	fields := strings.Fields(value)
	slices.Sort(fields)

	return fields
}

func withTrailingNewline(value []byte) []byte {
	value = slices.Clone(value)
	if len(value) == 0 || value[len(value)-1] != '\n' {
		value = append(value, '\n')
	}

	return value
}
