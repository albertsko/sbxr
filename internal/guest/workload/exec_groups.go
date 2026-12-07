package workload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// execOwners names exec resources that a live Exec call or Execution tears down itself.
type execOwners struct {
	mu  sync.Mutex
	ids map[string]struct{}
}

// claim marks id as owned until the returned release runs.
func (owners *execOwners) claim(id string) func() {
	owners.mu.Lock()
	owners.ids[id] = struct{}{}
	owners.mu.Unlock()

	return func() {
		owners.mu.Lock()
		delete(owners.ids, id)
		owners.mu.Unlock()
	}
}

func (owners *execOwners) owned(id string) bool {
	owners.mu.Lock()
	defer owners.mu.Unlock()

	_, ok := owners.ids[id]

	return ok
}

// execGroupGone reports a group removed before or during access.
// Kernfs returns ENODEV for a file of a cgroup removed after the file was opened.
func execGroupGone(err error) bool {
	return os.IsNotExist(err) || errors.Is(err, unix.ENODEV)
}

func killExecGroup(group string) error {
	if err := os.WriteFile(filepath.Join(group, "cgroup.kill"), []byte("1"), 0o600); err != nil && !execGroupGone(err) {
		return fmt.Errorf("kill exec cgroup: %w", err)
	}

	return nil
}

func execGroupEmpty(group string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(group, "cgroup.events"))
	if execGroupGone(err) {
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

	entries, err := os.ReadDir(group)
	if execGroupGone(err) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read empty exec cgroup: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			if err := removeEmptyExecGroup(filepath.Join(group, entry.Name())); err != nil {
				return err
			}
		}
	}

	if err := os.Remove(group); err != nil && !execGroupGone(err) {
		return fmt.Errorf("remove exec cgroup: %w", err)
	}

	return nil
}

// sweepExecGroups skips groups that owned reports; a nil owned sweeps every group.
func sweepExecGroups(ctx context.Context, terminate bool, owned func(string) bool, roots ...string) error {
	var (
		groups []string
		result error
	)

	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if os.IsNotExist(err) {
			continue
		}

		if err != nil {
			result = errors.Join(result, fmt.Errorf("list exec cgroups: %w", err))
			continue
		}

		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() && strings.HasPrefix(name, "exec-") && (owned == nil || !owned(name)) {
				groups = append(groups, filepath.Join(root, name))
			}
		}
	}
	// Queue every kill before spending the shared stop deadline on any group.
	if terminate {
		for _, group := range groups {
			result = errors.Join(result, killExecGroup(group))
		}
	}

	for _, group := range groups {
		result = errors.Join(result, sweepExecGroup(ctx, terminate, group, removeEmptyExecGroup))
	}

	return result
}

func sweepExecGroup(ctx context.Context, terminate bool, group string, remove func(string) error) error {
	var result error
	if terminate {
		result = waitExecGroupEmpty(ctx, group)
	}

	err := remove(group)
	if execGroupGone(err) {
		err = nil
	}

	return errors.Join(result, err)
}

func waitExecGroupEmpty(ctx context.Context, group string) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	for {
		empty, err := execGroupEmpty(group)
		if err != nil {
			return err
		}

		if empty {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for exec cgroup exit: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

// cleanupExecResource retains the bundle until the entire exec cgroup is empty.
func cleanupExecResource(dir, group string, deleteContainer func() error) error {
	empty, err := execGroupEmpty(group)
	if err != nil || !empty {
		return err
	}

	if err := removeEmptyExecGroup(group); err != nil {
		return err
	}

	if err := deleteContainer(); err != nil {
		return err
	}

	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove exec bundle: %w", err)
	}

	return nil
}

// finishExecStop completes cleanup even when no active session remains.
func finishExecStop(ctx context.Context, cleanup func(context.Context) error, roots ...string) error {
	return errors.Join(sweepExecGroups(ctx, true, nil, roots...), cleanup(ctx))
}
