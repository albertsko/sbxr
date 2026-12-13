package build

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestRuntimePackage(t *testing.T) {
	t.Parallel()

	root := fstest.MapFS{
		cliPath:                        {Data: []byte("host")},
		runtimePath + "Image":          {Data: []byte("kernel")},
		runtimePath + "libkrun.dylib":  {Data: []byte("library")},
		runtimePath + "initramfs.cpio": {Data: []byte("guest")},
	}

	makeManifest := func() []byte {
		t.Helper()

		data, err := Manifest(root, "1", "2", "3")
		if err != nil {
			t.Fatal(err)
		}

		return data
	}

	original := makeManifest()
	root[manifestPath] = &fstest.MapFile{Data: original}

	var first, second bytes.Buffer
	for _, out := range []*bytes.Buffer{&first, &second} {
		if err := Archive(out, root); err != nil {
			t.Fatal(err)
		}
	}

	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("package differs for identical input")
	}

	gz, err := gzip.NewReader(&first)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()

	reader := tar.NewReader(gz)
	for _, path := range []string{cliPath, runtimePath + "Image", runtimePath + "initramfs.cpio", runtimePath + "libkrun.dylib", manifestPath} {
		h, err := reader.Next()
		if err != nil || h.Name != "sbxr/"+path || h.Typeflag != tar.TypeReg {
			t.Fatalf("entry %s: %v, %v", path, h, err)
		}

		if path == cliPath && h.Mode != 0o755 {
			t.Fatal("CLI is not executable")
		}
	}

	if _, err := reader.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("unexpected archive tail: %v", err)
	}

	root[cliPath].Data = []byte("replacement")

	if bytes.Equal(original, makeManifest()) {
		t.Fatal("manifest ignored changed CLI")
	}

	delete(root, cliPath)

	if _, err := Manifest(root, "1", "2", "3"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing CLI: %v", err)
	}

	root["share/licenses/link"] = &fstest.MapFile{Mode: fs.ModeSymlink}
	if err := Archive(io.Discard, root); err == nil {
		t.Fatal("accepted a symlink")
	}
}
