package workload

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func killExecGroup(group string) error {
	if err := os.WriteFile(filepath.Join(group, "cgroup.kill"), []byte("1"), 0o600); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("kill exec cgroup: %w", err)
	}

	return nil
}

func execGroupEmpty(group string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(group, "cgroup.events"))
	if os.IsNotExist(err) {
		return true, nil
	}

	if err != nil {
		return false, fmt.Errorf("read exec cgroup events: %w", err)
	}

	for line := range strings.SplitSeq(string(data), "\n") {
		if line == "populated 0" {
			return true, nil
		}
	}

	return false, nil
}

func removeEmptyExecGroup(group string) error {
	empty, err := execGroupEmpty(group)
	if err != nil || !empty {
		return err
	}

	if err := os.Remove(group); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove exec cgroup: %w", err)
	}

	return nil
}

func sweepExecGroups(root string, terminate bool) error {
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("list exec cgroups: %w", err)
	}

	var result error

	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "exec-") {
			continue
		}

		group := filepath.Join(root, entry.Name())
		if terminate {
			result = errors.Join(result, killExecGroup(group))
		}

		result = errors.Join(result, removeEmptyExecGroup(group))
	}

	return result
}

func sweepGuestExecGroups(terminate bool) error {
	return errors.Join(
		sweepExecGroups("/sys/fs/cgroup/sbxr/workload", terminate),
		sweepExecGroups("/sys/fs/cgroup/sbxr", terminate),
	)
}
