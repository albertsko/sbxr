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

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func mergeBuildExecutors(observation *guestapi.GuestActivity, count uint32, err error) {
	// A recorded solve may own one or more executors. Do not add the two counts.
	observation.Counts.Builds = max(observation.Counts.Builds, count)
	if err != nil {
		observation.Complete = false
		observation.Reason = "build_executor_inventory_unavailable"
	}
}

const (
	executorCgroups = "/sys/fs/cgroup"
	executorBundles = "/var/lib/docker/buildkit/executor"
	executorParent  = "docker/buildkit"
)

// Moby 29.10.1 uses system.slice:docker:<id> or /docker/buildkit/<id> for its runc executor.
// Read kernel population (including descendants), not the lifetime of runc or the submitting peer.
func buildExecutors(ctx context.Context, groups, bundles string) (uint32, error) {
	const maxEntries = 8192

	live := make(map[string]bool)
	remaining := maxEntries

	var (
		count   uint32
		scanErr error
	)

	// A directory tree alone does not establish a working cgroup v2 view of the running daemon.
	if liveDaemon, err := cgroupPopulation(
		filepath.Join(groups, systemSlice, "docker.service"),
	); err != nil ||
		!liveDaemon {
		scanErr = errors.New("missing live Docker service cgroup")
	}

	for _, parent := range []string{".", systemSlice, "system.slice/docker.service", executorParent} {
		dir := filepath.Join(groups, parent)

		entries, err := executorEntries(dir, &remaining)
		if errors.Is(err, fs.ErrNotExist) && parent == executorParent {
			continue // The cgroupfs driver creates this parent on demand.
		}

		if err != nil {
			scanErr = err
			continue
		}

		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return count, fmt.Errorf("scan BuildKit executors: %w", err)
			}

			if !entry.IsDir() {
				continue
			}

			id := executorGroupID(parent, entry.Name())
			if id == "" {
				continue
			}

			populated, err := cgroupPopulation(filepath.Join(dir, entry.Name()))
			if err != nil {
				scanErr = err
			} else if populated && !live[id] {
				live[id] = true
				count++
			}
		}
	}

	// A bundle with no matching live cgroup may be starting, stopping, or using a different cgroup parent.
	// Never conclude zero from an unsupported layout. A stale bundle conservatively prevents idle.
	entries, err := executorEntries(bundles, &remaining)
	if err != nil {
		return count, err
	}

	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink != 0 || (entry.IsDir() && !live[entry.Name()]) {
			return count, errors.New("unclassified BuildKit executor bundle")
		}
	}

	return count, scanErr
}

func executorGroupID(parent, name string) string {
	var id string

	switch {
	case parent == executorParent:
		id = name
	case strings.HasPrefix(name, "system.slice:docker:"):
		id = strings.TrimPrefix(name, "system.slice:docker:")
	case parent == systemSlice && strings.HasPrefix(name, "docker-") && strings.HasSuffix(name, ".scope"):
		id = strings.TrimSuffix(strings.TrimPrefix(name, "docker-"), ".scope")
	}

	// BuildKit identity.NewID returns exactly 25 lower-case base36 characters, unlike a Docker container ID.
	if len(id) != 25 || strings.Trim(id, "0123456789abcdefghijklmnopqrstuvwxyz") != "" {
		return ""
	}

	return id
}

func executorEntries(path string, remaining *int) ([]fs.DirEntry, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open executor inventory: %w", err)
	}
	defer func() { _ = dir.Close() }()

	entries, err := dir.ReadDir(*remaining + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read executor inventory: %w", err)
	}

	if len(entries) > *remaining {
		return nil, errors.New("executor directory scan exceeded limit")
	}

	*remaining -= len(entries)

	return entries, nil
}
