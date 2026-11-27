package host

import (
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const portBlock = 512

// assignPortRange persists a separate dynamic Docker port range for each engine.
// The per-user daemon serializes host creation and owns the state directory.
func assignPortRange(state, dir, name string) error {
	path := filepath.Join(dir, "port-base")
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check port range: %w", err)
	}

	const (
		first = 16384
		slots = (65536 - first) / portBlock
	)

	var used [slots]bool

	paths, err := filepath.Glob(filepath.Join(state, "*", "port-base"))
	if err != nil {
		return fmt.Errorf("find host port assignments: %w", err)
	}

	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read port assignment: %w", err)
		}

		n, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || n < first || n >= 65536 || n%portBlock != 0 {
			return fmt.Errorf("invalid port assignment in %s", p)
		}

		used[(n-first)/portBlock] = true
	}

	start := int(crc32.ChecksumIEEE([]byte(name)) % slots)
	for i := range slots {
		slot := (i + start) % slots
		if !used[slot] {
			b := []byte(strconv.Itoa(first + slot*portBlock))
			if err := os.WriteFile(path, b, 0o600); err != nil {
				return fmt.Errorf("assign Docker port range: %w", err)
			}

			return nil
		}
	}

	return errors.New("all automatic Docker port ranges are assigned")
}
