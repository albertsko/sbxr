package dockerproxy

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// A pathological guest mount must not pin the observer or accumulate blocked workers across polls.
var legacyScanSlot = make(chan struct{}, 1)

func legacyInventory(ctx context.Context, root string) string {
	if !filepath.IsAbs(root) {
		return auxUnknown
	}

	select {
	case legacyScanSlot <- struct{}{}:
	case <-ctx.Done():
		return auxUnknown
	}

	done := make(chan string, 1)

	go func() {
		reason := legacyDirectoryReason(ctx, filepath.Join(root, "run", "docker", "plugins"),
			filepath.Join(root, "etc", "docker", "plugins"), filepath.Join(root, "usr", "lib", "docker", "plugins"))

		<-legacyScanSlot

		done <- reason
	}()

	select {
	case reason := <-done:
		if ctx.Err() != nil {
			return auxUnknown
		}

		return reason
	case <-ctx.Done():
		return auxUnknown
	}
}

// Moby's pkg/plugins/discovery.go resolves base/name.ext and base/name/name.ext.
// Never contact a plugin or open its spec: even a failed activation can invoke third-party code.
func legacyDirectoryReason(ctx context.Context, sockets, config, library string) string {
	remaining := auxMaxDrivers
	for _, root := range []string{sockets, config, library} {
		entries, status := legacyEntries(ctx, root, &remaining)
		if status != "" {
			return status
		}

		for _, entry := range entries {
			if ctx.Err() != nil {
				return auxUnknown
			}

			if entry.Type()&fs.ModeSymlink != 0 {
				return auxUnknown // Named lookup follows links even if directory scanning would skip them.
			}

			if !entry.IsDir() {
				if legacyCandidate(entry, root == sockets) {
					return auxLegacy
				}

				continue
			}

			// A disabled managed plugin may leave an empty subdirectory. Do not count the directory itself.
			children, status := legacyEntries(ctx, filepath.Join(root, entry.Name()), &remaining)
			if status != "" {
				return status
			}

			for _, child := range children {
				ext := filepath.Ext(child.Name())
				if child.Name() == entry.Name()+ext && legacyCandidate(child, root == sockets) {
					return auxLegacy
				}
			}
		}
	}

	if ctx.Err() != nil {
		return auxUnknown
	}

	return ""
}

func legacyCandidate(entry fs.DirEntry, sockets bool) bool {
	if sockets {
		return filepath.Ext(entry.Name()) == ".sock" && entry.Type()&(fs.ModeSocket|fs.ModeSymlink) != 0
	}

	switch filepath.Ext(entry.Name()) {
	case ".spec", ".json":
		return true // Unsupported or malformed registrations cannot certify an absent driver either.
	default:
		return false
	}
}

func legacyEntries(ctx context.Context, path string, remaining *int) ([]fs.DirEntry, string) {
	if ctx.Err() != nil {
		return nil, auxUnknown
	}

	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ""
	}

	if err != nil || !info.IsDir() {
		return nil, auxUnknown
	}

	dir, err := os.Open(path)
	if err != nil {
		return nil, auxUnknown
	}
	defer func() { _ = dir.Close() }()

	entries, err := dir.ReadDir(*remaining + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > *remaining {
		return nil, auxUnknown
	}

	*remaining -= len(entries)

	return entries, ""
}
