package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxCgroupEntries = 65536
	systemSlice      = "system.slice"
)

func populatedUnits(ctx context.Context, root string) (map[string]bool, error) {
	if _, err := os.Stat(filepath.Join(root, "cgroup.controllers")); err != nil {
		return nil, fmt.Errorf("check unified unit cgroups: %w", err)
	}

	inventory := cgroupInventory{units: make(map[string]bool), remaining: maxCgroupEntries}

	for _, slice := range []string{systemSlice, "user.slice", "sbxrshell.slice"} {
		path := filepath.Join(root, slice)
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) && slice != systemSlice {
			continue // systemd creates these slices on demand.
		}

		if _, err := inventory.visit(ctx, path); err != nil {
			return nil, err
		}
	}

	return inventory.units, nil
}

type cgroupInventory struct {
	units     map[string]bool
	remaining int
}

func (c *cgroupInventory) visit(ctx context.Context, path string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("inventory unit cgroups: %w", err)
	}

	live, err := cgroupPopulation(path)
	if err != nil {
		return false, err
	}

	name := filepath.Base(path)
	switch {
	case strings.HasSuffix(name, ".slice"):
		return c.visitSlice(ctx, path, live)
	case !live:
		return false, nil
	case strings.HasSuffix(name, ".scope"), strings.HasSuffix(name, ".service"):
		// Population includes descendants of the owning unit, even in delegated subtrees.
		// systemd prefixes reserved cgroup names (including leading underscores) with "_".
		name = strings.TrimPrefix(name, "_")
		if c.units[name] {
			return false, fmt.Errorf("duplicate populated unit cgroup %q", name)
		}

		c.units[name] = true

		return true, nil
	default:
		return false, fmt.Errorf("no unit owns populated cgroup %q", path)
	}
}

func (c *cgroupInventory) visitSlice(ctx context.Context, path string, populated bool) (bool, error) {
	// A PID directly in a slice has no owning service or scope.
	procs, err := os.Open(filepath.Join(path, "cgroup.procs"))
	if err != nil {
		return false, fmt.Errorf("open unit slice processes: %w", err)
	}
	defer func() { _ = procs.Close() }()

	_, err = io.ReadFull(procs, make([]byte, 1))
	if err == nil {
		return false, fmt.Errorf("unowned process in unit slice %q", path)
	}

	if !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read unit slice processes: %w", err)
	}

	dir, err := os.Open(path)
	if err != nil {
		return false, fmt.Errorf("open unit slice: %w", err)
	}
	defer func() { _ = dir.Close() }()

	entries, err := dir.ReadDir(c.remaining + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("list unit slice: %w", err)
	}

	c.remaining -= len(entries)
	if c.remaining < 0 {
		return false, errors.New("unit cgroup inventory exceeds limit")
	}

	found := false

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		live, err := c.visit(ctx, filepath.Join(path, entry.Name()))
		if err != nil {
			return false, err
		}

		found = found || live
	}

	if found != populated {
		return false, fmt.Errorf("inconsistent population in unit slice %q", path)
	}

	return found, nil
}

func cgroupPopulation(path string) (bool, error) {
	f, err := os.Open(filepath.Join(path, "cgroup.events"))
	if err != nil {
		return false, fmt.Errorf("open unit cgroup events: %w", err)
	}
	defer func() { _ = f.Close() }()

	const limit = 4096

	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return false, fmt.Errorf("read unit cgroup events: %w", err)
	}

	if len(raw) > limit {
		return false, errors.New("unit cgroup events exceed limit")
	}

	var seen, live bool

	for line := range strings.Lines(string(raw)) {
		key, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if key != "populated" {
			continue
		}

		if seen || !ok || (value != "0" && value != "1") {
			return false, fmt.Errorf("invalid population in %q", path)
		}

		seen, live = true, value == "1"
	}

	if !seen {
		return false, fmt.Errorf("missing population in %q", path)
	}

	return live, nil
}
