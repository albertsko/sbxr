// Package layout locates the payload files installed beside the sbxr binary.
package layout

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

const (
	KernelFormatRaw = iota
	KernelFormatELF
)

// Paths contains the absolute paths to an sbxr installation's VM payloads.
type Paths struct {
	LibDir       string
	Libkrun      string
	Kernel       string
	KernelFormat int
	Initramfs    string
	RootImage    string
	Manifest     string
}

// Find resolves the running executable before locating and validating its payloads.
func Find() (Paths, error) {
	executable, err := os.Executable()
	if err != nil {
		return Paths{}, fmt.Errorf("find executable: %w", err)
	}

	return findFromExecutable(executable, runtime.GOOS)
}

func findFromExecutable(executable, goos string) (Paths, error) {
	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve executable %q: %w", executable, err)
	}

	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return Paths{}, fmt.Errorf("make executable path absolute: %w", err)
	}

	libName, err := libkrunName(goos)
	if err != nil {
		return Paths{}, err
	}

	libDir := filepath.Clean(filepath.Join(filepath.Dir(resolved), "..", "libexec", "sbxr"))

	paths := Paths{
		LibDir:       libDir,
		Libkrun:      filepath.Join(libDir, libName),
		Kernel:       filepath.Join(libDir, "kernel"),
		KernelFormat: 0,
		Initramfs:    filepath.Join(libDir, "initramfs.cpio"),
		RootImage:    filepath.Join(libDir, "root.ext4"),
		Manifest:     filepath.Join(libDir, "manifest.json"),
	}
	for name, path := range map[string]string{
		"libkrun":    paths.Libkrun,
		"kernel":     paths.Kernel,
		"initramfs":  paths.Initramfs,
		"root image": paths.RootImage,
		"manifest":   paths.Manifest,
	} {
		if err := requireFile(name, path); err != nil {
			return Paths{}, err
		}
	}

	format, err := readKernelFormat(paths.Manifest)
	if err != nil {
		return Paths{}, err
	}

	paths.KernelFormat = format

	return paths, nil
}

func libkrunName(goos string) (string, error) {
	switch goos {
	case "darwin":
		return "libkrun.1.dylib", nil
	case "linux":
		return "libkrun.so.1", nil
	default:
		return "", fmt.Errorf("libkrun is not packaged for %s: %w", goos, errors.ErrUnsupported)
	}
}

func requireFile(name, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("find %s at %q: %w", name, path, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("find %s at %q: not a regular file", name, path)
	}

	return nil
}

func readKernelFormat(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("read image manifest %q: %w", path, err)
	}

	var manifest struct {
		KernelFormat string `json:"kernel_format"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return 0, fmt.Errorf("parse image manifest %q: %w", path, err)
	}

	switch manifest.KernelFormat {
	case "raw":
		return KernelFormatRaw, nil
	case "elf":
		return KernelFormatELF, nil
	default:
		return 0, fmt.Errorf("parse image manifest %q: unknown kernel format %q", path, manifest.KernelFormat)
	}
}
