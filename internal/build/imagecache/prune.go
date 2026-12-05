// Package imagecache removes old completed guest image builds.
package imagecache

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// Prune retains the current build and recent completed builds.
func Prune(cacheHome, keep string, now time.Time) error {
	cacheHome, keep = filepath.Clean(cacheHome), filepath.Clean(keep)
	root := filepath.Join(cacheHome, "sbxr", "deps", "image")

	resolved, err := filepath.EvalSymlinks(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("resolve image cache: %w", err)
	}

	home, err := filepath.EvalSymlinks(cacheHome)
	if err != nil {
		return fmt.Errorf("resolve cache home: %w", err)
	}

	if resolved != filepath.Join(home, "sbxr", "deps", "image") || filepath.Dir(keep) != root {
		return nil
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("read image cache: %w", err)
	}

	type candidate struct {
		name     string
		modified time.Time
	}

	var completed []candidate

	for _, entry := range entries {
		name := filepath.Join(root, entry.Name())
		if name == keep || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(entry.Name()) ||
			entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}

		completedBuild, err := complete(name)
		if err != nil {
			return err
		}

		if !completedBuild {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("stat cache entry: %w", err)
		}

		completed = append(completed, candidate{name: name, modified: info.ModTime()})
	}

	slices.SortFunc(completed, func(a, b candidate) int {
		if order := b.modified.Compare(a.modified); order != 0 {
			return order
		}

		return cmp.Compare(b.name, a.name)
	})

	for _, entry := range completed[min(4, len(completed)):] {
		if entry.modified.Before(now.Add(-2 * time.Hour)) {
			if err := os.RemoveAll(entry.name); err != nil {
				return fmt.Errorf("prune cache entry: %w", err)
			}
		}
	}

	return nil
}

func complete(name string) (bool, error) {
	builds, err := os.ReadDir(name)
	if err != nil {
		return false, fmt.Errorf("read image build directory: %w", err)
	}

	if len(builds) == 0 {
		return false, nil
	}

	for _, build := range builds {
		if (build.Name() != "linux-amd64" && build.Name() != "linux-arm64") ||
			!build.IsDir() || build.Type()&os.ModeSymlink != 0 {
			return false, nil
		}

		info, err := os.Lstat(filepath.Join(name, build.Name(), "SHA256SUMS"))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("stat image completion marker: %w", err)
		}

		if !info.Mode().IsRegular() {
			return false, nil
		}
	}

	return true, nil
}
