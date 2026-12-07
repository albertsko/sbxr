package vmstore

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func FuzzArchiveHeader(f *testing.F) {
	f.Add([]byte{})
	f.Add(make([]byte, 1024))

	var header bytes.Buffer

	w := tar.NewWriter(&header)
	if err := w.WriteHeader(&tar.Header{Name: archiveDiskName, Size: 1, Typeflag: tar.TypeReg}); err != nil {
		f.Fatal(err)
	}

	f.Add(header.Bytes())
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 2048 {
			t.Skip()
		}

		h, err := readArchiveHeader(bytes.NewReader(data))
		if err != nil {
			return
		}

		if h.Name != archiveConfigName && h.Name != archiveManifestName && h.Name != archiveDiskName {
			t.Fatalf("accepted unexpected name %q", h.Name)
		}

		if h.Size <= 0 || h.Size > archiveDiskLimit || h.Linkname != "" {
			t.Fatalf("accepted unsafe header: %+v", h)
		}
	})
}

func FuzzArchiveManifest(f *testing.F) {
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"version":1,"boot_abi":1,"arch":"` + runtime.GOARCH +
		`","config":{"size":1,"sha256":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},` +
		`"disk":{"size":1099511627776,"sha256":"` +
		`sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > archiveManifestLimit+1 {
			t.Skip()
		}

		manifest, err := decodeManifest(data, runtime.GOARCH)
		if err != nil {
			return
		}

		if manifest.Arch != runtime.GOARCH || manifest.Config.Size <= 0 || manifest.Config.Size > archiveConfigLimit ||
			manifest.Disk.Size <= 0 || manifest.Disk.Size > archiveDiskLimit {
			t.Fatalf("accepted unsafe manifest: %+v", manifest)
		}
	})
}

func FuzzArchiveStream(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0x28, 0xb5, 0x2f, 0xfd})

	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		f.Fatal(err)
	}

	f.Add(encoder.EncodeAll(make([]byte, 1024), nil))
	raw := smallArchive(f)
	f.Add(encoder.EncodeAll(raw, nil))
	f.Add(encoder.EncodeAll(raw[:len(raw)-1], nil))
	raw[156] = tar.TypeXHeader
	archiveHeaderChecksum(raw[:512])
	f.Add(encoder.EncodeAll(raw, nil))
	encoder.Close()
	f.Fuzz(func(t *testing.T, data []byte) {
		// Bound decoded work before exercising the streaming parser on a private disk.
		decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64<<20),
			zstd.WithDecoderMaxWindow(8<<20), zstd.WithDecodeAllCapLimit(true))
		if err != nil {
			t.Fatal(err)
		}

		decoded, decodeErr := decoder.DecodeAll(data, make([]byte, 0, 1<<20))
		decoder.Close()

		if errors.Is(decodeErr, zstd.ErrDecoderSizeExceeded) {
			t.Skip("decoded input exceeds 1 MiB")
		}

		disk, err := os.Create(filepath.Join(t.TempDir(), "disk"))
		if err != nil {
			t.Fatal(err)
		}
		defer disk.Close()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		contents, streamErr := readImportArchive(ctx, bytes.NewReader(data), disk)
		if decodeErr != nil && streamErr == nil {
			t.Fatalf("stream accepted failed compression: %v", decodeErr)
		}

		if streamErr != nil {
			return
		}

		if len(contents.manifestData) == 0 || len(contents.manifestData) > archiveManifestLimit ||
			len(contents.configData) == 0 || len(contents.configData) > archiveConfigLimit ||
			contents.diskSize <= 0 || contents.diskSize > int64(len(decoded)) {
			t.Fatalf("accepted incomplete contents: %+v", contents)
		}

		info, err := disk.Stat()
		if err != nil {
			t.Fatal(err)
		}

		if info.Size() != contents.diskSize {
			t.Fatalf("restored disk size: got %d, want %d", info.Size(), contents.diskSize)
		}

		restored, err := os.ReadFile(disk.Name())
		if err != nil || int64(len(restored)) != contents.diskSize ||
			contents.diskDigest != fmt.Sprintf("sha256:%x", sha256.Sum256(restored)) {
			t.Fatalf("restored disk does not match stream: %v", err)
		}
	})
}
