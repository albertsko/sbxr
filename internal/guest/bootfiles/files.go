// Package bootfiles supplies the host-owned runtime systemd configuration.
package bootfiles

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Files contains regular runtime files with paths rooted at run/systemd.
//
//go:embed run/systemd
var Files embed.FS

// Install populates a fresh /run filesystem with the host runtime configuration.
func Install(runDir string) error {
	const null = "/dev/null"

	if err := fs.WalkDir(Files, "run", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		return installFile(runDir, name, entry)
	}); err != nil {
		return fmt.Errorf("install runtime files: %w", err)
	}

	for _, link := range []struct{ name, target string }{
		{"multi-user.target.wants/sbxr-guest.service", "../sbxr-guest.service"},
		{"multi-user.target.wants/sbxr-docker-proxy.service", "../sbxr-docker-proxy.service"},
		{"multi-user.target.wants/systemd-networkd.service", "/usr/lib/systemd/system/systemd-networkd.service"},
		{"getty.target", null},
		{"getty@.service", null},
		{"serial-getty@.service", null},
	} {
		name := filepath.Join(runDir, "systemd", "system", link.name)
		if err := makeDirectory(filepath.Dir(name)); err != nil {
			return fmt.Errorf("create runtime link directory: %w", err)
		}

		if err := os.Symlink(link.target, name); err != nil {
			return fmt.Errorf("install runtime link: %w", err)
		}
	}

	return nil
}

func installFile(runDir, name string, entry fs.DirEntry) error {
	target := filepath.Join(runDir, strings.TrimPrefix(name, "run/"))
	if name == "run" {
		return nil
	}

	if entry.IsDir() {
		return makeDirectory(target)
	}

	body, err := Files.ReadFile(name)
	if err != nil {
		return fmt.Errorf("read runtime payload %s: %w", name, err)
	}

	// Runtime configuration is public and must be readable by systemd services.
	if err := os.WriteFile(target, body, 0o644); err != nil { //nolint:gosec // Public runtime configuration.
		return fmt.Errorf("write runtime payload %s: %w", target, err)
	}

	return nil
}

func makeDirectory(name string) error {
	if err := os.MkdirAll(name, 0o755); err != nil { //nolint:gosec // Public runtime directory.
		return fmt.Errorf("create runtime directory %s: %w", name, err)
	}

	return nil
}
