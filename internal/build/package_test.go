package build

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/elf"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestLinuxPackage(t *testing.T) {
	t.Parallel()

	for target, image := range map[string]string{"linux-arm64": "Image", "linux-amd64": "vmlinux"} {
		root := fstest.MapFS{
			cliPath:                        {Data: []byte("host")},
			runtimePath + image:            {Data: []byte("kernel")},
			runtimePath + "libkrun.so":     {Data: []byte("library")},
			runtimePath + "initramfs.cpio": {Data: []byte("guest")},
		}

		data, err := Manifest(root, target, "1", "2", "3")
		if err != nil {
			t.Fatal(err)
		}

		var m manifest
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}

		if m.Target != target || len(m.SHA256) != len(root) {
			t.Fatalf("%s: %s", target, data)
		}

		for path := range root {
			if len(m.SHA256[path]) != 64 {
				t.Errorf("%s: missing digest for %s", target, path)
			}
		}

		root[manifestPath] = &fstest.MapFile{Data: data}
		if err := Archive(io.Discard, root); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLinuxDependencies(t *testing.T) {
	t.Parallel()

	libs := []string{"libc.so.6", "libgcc_s.so.1"}

	needs := []elf.DynamicVersionNeed{
		{Name: libs[0], Needs: []elf.DynamicVersionDep{{Dep: "GLIBC_2.2.5"}, {Dep: "GLIBC_2.35"}}},
		{Name: libs[1], Needs: []elf.DynamicVersionDep{{Dep: "GCC_3.0"}}},
	}
	if err := checkDependencies(libs, needs); err != nil {
		t.Fatal(err)
	}

	if err := checkDependencies([]string{"libkrunfw.so", "libc.so.6"}, needs); err == nil {
		t.Fatal("accepted external firmware")
	}

	if err := checkDependencies(libs, nil); err == nil {
		t.Fatal("accepted missing symbol versions")
	}

	for _, name := range []string{"GLIBC_2.36", "GLIBC_2.35.1", "GLIBC_2.100", "GLIBC_PRIVATE", "GLIBC_ABI_DT_RELR"} {
		needs[0].Needs[1].Dep = name
		if err := checkDependencies(libs, needs); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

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

		data, err := Manifest(root, "darwin-arm64", "1", "2", "3")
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

	if _, err := Manifest(root, "darwin-arm64", "1", "2", "3"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing CLI: %v", err)
	}

	root["share/licenses/link"] = &fstest.MapFile{Mode: fs.ModeSymlink}
	if err := Archive(io.Discard, root); err == nil {
		t.Fatal("accepted a symlink")
	}
}
