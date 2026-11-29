package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const maxShellScopes = 4096

func shellScopeCount() (uint32, error) {
	const root = "/sys/fs/cgroup"
	if _, err := os.Stat(root + "/cgroup.controllers"); err != nil {
		return 0, fmt.Errorf("check unified cgroup hierarchy: %w", err)
	}

	const slice = root + "/sbxrshell.slice"

	dir, err := os.Open(slice)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil // systemd creates the slice on first use.
	}

	if err != nil {
		return 0, fmt.Errorf("open shell slice: %w", err)
	}

	defer func() { _ = dir.Close() }()

	entries, err := dir.ReadDir(maxShellScopes + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, fmt.Errorf("list shell scopes: %w", err)
	}

	if len(entries) > maxShellScopes {
		return 0, errors.New("shell scope inventory limit exceeded")
	}

	var count uint32

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		events, err := os.ReadFile(filepath.Join(slice, entry.Name(), "cgroup.events"))
		if err != nil {
			return 0, fmt.Errorf("read shell scope events: %w", err)
		}

		switch {
		case bytes.Contains(events, []byte("populated 1\n")):
			count++
		case bytes.Contains(events, []byte("populated 0\n")):
		default:
			return 0, errors.New("unknown shell scope population")
		}
	}

	return count, nil
}
