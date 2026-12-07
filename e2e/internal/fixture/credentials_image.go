package fixture

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/host/roots"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

const nonRootUser = "123:456"

// CredentialImage adds a static non-root HTTPS probe without changing the base image's roots.
func CredentialImage(t *testing.T, base string, emptyEntrypoint bool, protocol string) (string, func()) {
	t.Helper()

	image := empty.Image
	if base != "" {
		image = upstreamImage(t, base)
	}

	image = addCredentialProbe(t, image)
	//nolint:exhaustruct_v5 // Only process metadata used by the fixture is set.
	config := v1.Config{
		User:       nonRootUser,
		Entrypoint: []string{"/credential-probe"},
		Cmd:        []string{"initial", protocol},
		Env:        []string{"SSL_CERT_FILE=/image-original.pem", "NODE_EXTRA_CA_CERTS=/image-original.pem"},
	}
	if emptyEntrypoint {
		config.Entrypoint = nil
		config.Cmd = nil
	}

	return publishImage(t, withProcess(t, image, config))
}

// CredentialDockerArchive supplies a local probe with public roots but no VM CA through Docker load.
func CredentialDockerArchive(t *testing.T) []byte {
	t.Helper()

	image := buildImage(t, []imageFile{{"etc/ssl/certs/ca-certificates.crt", 0o444, roots.PEM()}}, v1.Config{})
	image = addCredentialProbe(t, image)
	//nolint:exhaustruct_v5 // Only process metadata used by the fixture is set.
	image = withProcess(t, image, v1.Config{User: nonRootUser, Entrypoint: []string{"/credential-probe"}})

	tag, err := name.NewTag("credential-probe:latest")
	if err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer
	if err := tarball.Write(tag, image, &output); err != nil {
		t.Fatal(err)
	}

	return output.Bytes()
}

func addCredentialProbe(t *testing.T, image v1.Image) v1.Image {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "credential-probe")
	command := exec.CommandContext(
		t.Context(),
		"go",
		"build",
		"-o",
		binary,
		"../internal/fixture/testdata/credentials/main.go",
	)

	command.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build credential probe: %v %s", err, output)
	}

	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}

	var layer bytes.Buffer

	writer := tar.NewWriter(&layer)
	//nolint:exhaustruct_v5 // A regular executable with deterministic default metadata suffices.
	if err := writer.WriteHeader(
		&tar.Header{Name: "credential-probe", Mode: 0o755, Size: int64(len(data))},
	); err != nil {
		t.Fatal(err)
	}

	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	image = appendLayer(t, image, layer.Bytes())

	return recordOriginalTrust(t, image)
}

func recordOriginalTrust(t *testing.T, image v1.Image) v1.Image {
	t.Helper()

	files, links := originalTrustFiles(t, image)

	hashes := map[string]string{}

	var original []byte

	for _, filename := range []string{
		"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt",
		"/etc/ssl/ca-bundle.pem", "/etc/pki/tls/cacert.pem",
		"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", "/etc/ssl/cert.pem",
		"/run/sbxr/ca.pem", "/run/sbxr/ca-bundle.pem",
	} {
		resolved := filename
		for range 16 {
			target, ok := links[resolved]
			if !ok {
				break
			}

			if path.IsAbs(target) {
				resolved = target
			} else {
				resolved = path.Join(path.Dir(resolved), target)
			}
		}

		data, ok := files[resolved]
		if !ok {
			hashes[filename] = "absent"
			continue
		}

		hashes[filename] = fmt.Sprintf("%x", sha256.Sum256(data))
		if original == nil {
			original = data
		}
	}

	metadata, err := json.Marshal(hashes)
	if err != nil {
		t.Fatal(err)
	}

	var layer bytes.Buffer

	writer := tar.NewWriter(&layer)
	for filename, data := range map[string][]byte{"original-trust.json": metadata, "image-original.pem": original} {
		//nolint:exhaustruct_v5 // Only regular file metadata is relevant.
		if err := writer.WriteHeader(&tar.Header{Name: filename, Mode: 0o444, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}

		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	return appendLayer(t, image, layer.Bytes())
}

func originalTrustFiles(t *testing.T, image v1.Image) (map[string][]byte, map[string]string) {
	t.Helper()

	reader := mutate.Extract(image)
	defer func() { _ = reader.Close() }()

	archive := tar.NewReader(reader)
	files, links := map[string][]byte{}, map[string]string{}

	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		key := "/" + path.Clean(strings.TrimPrefix(header.Name, "/"))
		if header.Typeflag == tar.TypeSymlink || header.Typeflag == tar.TypeLink {
			links[key] = header.Linkname
			continue
		}

		if strings.Contains(key, "ssl") || strings.Contains(key, "pki") {
			data, err := io.ReadAll(archive)
			if err != nil {
				t.Fatal(err)
			}

			files[key] = data
		}
	}

	return files, links
}
