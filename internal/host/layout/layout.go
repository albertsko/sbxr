// Package layout locates the payload files installed beside the sbxr binary.
package layout

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Paths contains the absolute paths to an sbxr installation's VM payloads.
type Paths struct {
	LibDir    string
	Libkrun   string
	Kernel    string
	Initramfs string
	RootImage string
	Manifest  string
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
		LibDir:    libDir,
		Libkrun:   filepath.Join(libDir, libName),
		Kernel:    filepath.Join(libDir, "kernel"),
		Initramfs: filepath.Join(libDir, "initramfs.cpio"),
		RootImage: filepath.Join(libDir, "root.ext4"),
		Manifest:  filepath.Join(libDir, "manifest.json"),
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
