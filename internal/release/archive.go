package release

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"strings"
)

const (
	runtimePath  = "libexec/sbxr/"
	manifestPath = runtimePath + "manifest.json"
	licenses     = "share/licenses/"
	licensePath  = licenses + "LICENSE.md"
)

type manifest struct {
	Version string            `json:"version"`
	Target  string            `json:"target"`
	Kernel  string            `json:"kernel"`
	Libkrun string            `json:"libkrun"`
	SHA256  map[string]string `json:"sha256"`
}

func (c candidate) components() (string, string) {
	kernel, library := "Image", "libkrun.so"
	if c.Target == "darwin-arm64" {
		library = "libkrun.dylib"
	}

	if c.Target == "linux-amd64" {
		kernel = "vmlinux"
	}

	return runtimePath + kernel, runtimePath + library
}

func (r release) archive(input io.Reader, c candidate) error {
	src := bufio.NewReader(input)

	gz, err := gzip.NewReader(src)
	if err != nil {
		return fmt.Errorf("open gzip stream: %w", err)
	}

	defer func() { _ = gz.Close() }()

	gz.Multistream(false)

	kernel, library := c.components()

	files := map[string]string{
		"bin/sbxr": "", runtimePath + "initramfs.cpio": "", kernel: "", library: "",
		manifestPath: "", licensePath: "", licenses + "libkrun.LICENSE": "",
		licenses + "linux/COPYING": "", licenses + "linux/LICENSES/preferred/GPL-2.0": "",
		licenses + "linux/LICENSES/exceptions/Linux-syscall-note": "",
	}

	sources, err := goLicenseFiles(c.Target)
	if err != nil {
		return err
	}

	for name := range sources {
		files[name] = ""
	}

	if err := scan(tar.NewReader(gz), files); err != nil {
		return err
	}

	// Read through the gzip trailer to check its CRC and reject appended archives.
	if n, err := gz.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		return errors.New("invalid gzip trailer or trailing tar data")
	}

	if _, err := src.ReadByte(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after gzip stream")
	}

	license, err := os.ReadFile("LICENSE.md")
	if err != nil {
		return fmt.Errorf("read repository license: %w", err)
	}

	if files[licensePath] != fmt.Sprintf("%x", sha256.Sum256(license)) {
		return errors.New("packaged LICENSE.md differs from repository license")
	}

	if files[kernel] != c.KernelSHA256 || files[library] != c.LibkrunSHA256 {
		return errors.New("kernel or libkrun differs from pinned SHA256")
	}

	// Reproduce the builder's canonical JSON, including the exact runtime file set.
	m := manifest{r.Version, c.Target, r.Kernel, r.Libkrun, map[string]string{}}
	for _, name := range []string{"bin/sbxr", runtimePath + "initramfs.cpio", kernel, library} {
		m.SHA256[name] = files[name]
	}

	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("encode package manifest: %w", err)
	}

	if string(data)+"\n" != files[manifestPath] {
		return errors.New("package manifest differs from expected target, versions or runtime hashes")
	}

	for name, source := range sources {
		data, err := os.ReadFile(source)
		if err != nil {
			return fmt.Errorf("read %s: %w", source, err)
		}

		if files[name] != fmt.Sprintf("%x", sha256.Sum256(data)) {
			return fmt.Errorf("changed Go license or notice %q", name)
		}
	}

	return nil
}

// Recompute the host and guest dependency set instead of trusting an inventory in the archive.
func goLicenseFiles(target string) (map[string]string, error) {
	system, arch, _ := strings.Cut(target, "-")
	cmd := exec.CommandContext(context.Background(), "tasks/licenses", "--go-files")

	cmd.Env = append(os.Environ(), "GOOS="+system, "GOARCH="+arch, "CGO_ENABLED=1")
	cmd.Stderr = os.Stderr

	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list Go licenses for %s: %w", target, err)
	}

	files := make(map[string]string)

	for line := range strings.Lines(string(data)) {
		source, name, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "|")
		if !ok {
			return nil, fmt.Errorf("invalid Go license entry %q", line)
		}

		files[path.Join(licenses, "go", name)] = source
	}

	return files, nil
}

func scan(tr *tar.Reader, files map[string]string) error {
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("read package header: %w", err)
		}

		name, ok := strings.CutPrefix(h.Name, "sbxr/")
		if !ok || !fs.ValidPath(name) || strings.Contains(name, `\`) || h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > 512<<20 {
			return fmt.Errorf("invalid package member %q", h.Name)
		}

		if err := record(tr, files, name); err != nil {
			return err
		}
	}

	for name, value := range files {
		if value == "" {
			return fmt.Errorf("missing package member %q", name)
		}
	}

	return nil
}

func record(tr *tar.Reader, files map[string]string, name string) error {
	prev, required := files[name]
	if prev != "" {
		return fmt.Errorf("duplicate package member %q", name)
	}

	if !required {
		return fmt.Errorf("unexpected package member %q", name)
	}

	if name == manifestPath {
		data, err := io.ReadAll(io.LimitReader(tr, 4096))
		if err != nil {
			return fmt.Errorf("read manifest: %w", err)
		}

		files[name] = string(data)

		return nil
	}

	sum := sha256.New()
	if _, err := io.Copy(sum, tr); err != nil {
		return fmt.Errorf("hash %q: %w", name, err)
	}

	files[name] = fmt.Sprintf("%x", sum.Sum(nil))

	return nil
}
