package dockerproxy

import (
	"archive/tar"
	"bytes"
	"testing"
)

const testArchiveName = "ca.pem"

func TestResolveImageLink(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		source    string
		target    string
		want      string
		wantError bool
	}{
		{
			name:   "absolute",
			source: "/etc/ssl/certs/ca-certificates.crt",
			target: "/roots/mozilla.pem",
			want:   "/roots/mozilla.pem",
		},
		{
			name:   "relative",
			source: "/etc/pki/tls/certs/ca-bundle.crt",
			target: "../../ca-trust/extracted/pem/tls-ca-bundle.pem",
			want:   "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
		},
		{
			name:      "relative escape",
			source:    "/etc/ssl/certs/ca-certificates.crt",
			target:    "../../../../host-secret",
			wantError: true,
		},
		{
			name:      "absolute escape",
			source:    "/etc/ssl/cert.pem",
			target:    "/../host-secret",
			wantError: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := resolveImageLink(test.source, test.target)
			if (err != nil) != test.wantError {
				t.Fatalf("resolveImageLink error = %v, wantError %t", err, test.wantError)
			}

			if err == nil && got != test.want {
				t.Fatalf("resolveImageLink = %q, want %q", got, test.want)
			}
		})
	}
}

func TestReadArchiveEntryLimitsAndTypes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		header    tar.Header
		body      []byte
		wantLink  string
		wantBody  string
		wantError bool
	}{
		{
			name:     "regular",
			header:   tar.Header{Name: testArchiveName, Mode: 0o444, Typeflag: tar.TypeReg, Size: 5},
			body:     []byte("roots"),
			wantBody: "roots",
		},
		{
			name:     "symlink",
			header:   tar.Header{Name: testArchiveName, Mode: 0o777, Typeflag: tar.TypeSymlink, Linkname: "/roots.pem"},
			wantLink: "/roots.pem",
		},
		{
			name:      "directory",
			header:    tar.Header{Name: "certs", Mode: 0o755, Typeflag: tar.TypeDir},
			wantError: true,
		},
		{
			name: "oversized",
			header: tar.Header{
				Name:     testArchiveName,
				Mode:     0o444,
				Typeflag: tar.TypeReg,
				Size:     maxImageRootBytes + 1,
			},
			body:      make([]byte, maxImageRootBytes+1),
			wantError: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			archive := makeTestArchive(t, test.header, test.body)

			entry, err := decodeImageRootArchive(bytes.NewReader(archive))
			if (err != nil) != test.wantError {
				t.Fatalf("decodeArchiveEntry error = %v, wantError %t", err, test.wantError)
			}

			if err != nil {
				return
			}

			if entry.linkTarget != test.wantLink || string(entry.data) != test.wantBody {
				t.Fatalf("entry = %#v, want link %q body %q", entry, test.wantLink, test.wantBody)
			}
		})
	}
}

func makeTestArchive(t *testing.T, header tar.Header, body []byte) []byte {
	t.Helper()

	var buffer bytes.Buffer

	writer := tar.NewWriter(&buffer)
	if err := writer.WriteHeader(&header); err != nil {
		t.Fatal(err)
	}

	if _, err := writer.Write(body); err != nil {
		t.Fatal(err)
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	return buffer.Bytes()
}
