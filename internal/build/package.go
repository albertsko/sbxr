package build

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
)

const (
	cliPath      = "bin/sbxr"
	runtimePath  = "libexec/sbxr/"
	manifestPath = runtimePath + "manifest.json"
)

type manifest struct {
	Version string            `json:"version"`
	Target  string            `json:"target"`
	Kernel  string            `json:"kernel"`
	Libkrun string            `json:"libkrun"`
	SHA256  map[string]string `json:"sha256"`
}

// Manifest hashes the installed runtime, independent of its installation prefix.
func Manifest(root fs.FS, target, version, kernel, libkrun string) ([]byte, error) {
	if version == "" || kernel == "" || libkrun == "" {
		return nil, errors.New("missing package or component version")
	}

	image, library := "Image", "libkrun.so"

	switch target {
	case "darwin-arm64":
		library = "libkrun.dylib"
	case "linux-amd64":
		image = "vmlinux"
	case "linux-arm64":
	default:
		return nil, fmt.Errorf("unsupported package target: %s", target)
	}

	m := manifest{Version: version, Target: target, Kernel: kernel, Libkrun: libkrun, SHA256: make(map[string]string)}

	for _, path := range []string{cliPath, runtimePath + image, runtimePath + library, runtimePath + "initramfs.cpio"} {
		data, err := fs.ReadFile(root, path)
		if err != nil {
			return nil, fmt.Errorf("read runtime component: %w", err)
		}

		if len(data) == 0 {
			return nil, fmt.Errorf("empty runtime component: %s", path)
		}

		m.SHA256[path] = fmt.Sprintf("%x", sha256.Sum256(data))
	}

	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode manifest: %w", err)
	}

	return append(data, '\n'), nil
}

// Archive normalizes timestamps, ownership, permissions and entry order.
func Archive(dst io.Writer, root fs.FS) error {
	gz := gzip.NewWriter(dst)
	out := tar.NewWriter(gz)

	err := fs.WalkDir(root, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		if !entry.Type().IsRegular() {
			return fmt.Errorf("not a regular package file: %s", path)
		}

		return addFile(out, root, path)
	})

	return errors.Join(err, out.Close(), gz.Close())
}

func addFile(out *tar.Writer, root fs.FS, path string) error {
	var h tar.Header

	h.Name, h.Mode = "sbxr/"+path, 0o644
	switch path {
	case cliPath, runtimePath + "libkrun.dylib", runtimePath + "libkrun.so":
		h.Mode = 0o755
	case manifestPath, runtimePath + "Image", runtimePath + "vmlinux", runtimePath + "initramfs.cpio":
	default:
		if !strings.HasPrefix(path, "share/licenses/") {
			return fmt.Errorf("unexpected package file: %s", path)
		}
	}

	f, err := root.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("inspect %s: %w", path, err)
	}

	h.Size = info.Size()
	if err := out.WriteHeader(&h); err != nil {
		return fmt.Errorf("archive %s: %w", path, err)
	}

	if _, err := io.Copy(out, f); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}

	return nil
}
