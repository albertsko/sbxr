package workload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestAbortDoesNotSignalSnapshotPIDs(t *testing.T) {
	t.Parallel()
	children := NewChildren(t.Context(), false)

	process, err := os.StartProcess(
		"/bin/sleep",
		[]string{"sleep", "30"},
		&os.ProcAttr{Files: []*os.File{os.Stdin, os.Stdout, os.Stderr}},
	)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = process.Kill(); _, _ = process.Wait() }()

	group := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(group, "cgroup.procs"),
		fmt.Appendf(nil, "%d\n99999999\n", process.Pid),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	console, err := os.CreateTemp(t.TempDir(), "console")
	if err != nil {
		t.Fatal(err)
	}
	defer console.Close()

	launch := &execLaunch{children: children, group: group, console: console, cleanup: func() {}}
	if _, err := launch.finish(
		filepath.Join(group, "missing-pid"),
		func(int, *os.File, func()) (*Execution, error) {
			t.Fatal("unexpected registration")
			return nil, errors.New("unexpected registration")
		},
	); !errors.Is(
		err,
		os.ErrNotExist,
	) {
		t.Errorf("abort: %v", err)
	}

	if running, err := processRunning(process.Pid); err != nil || !running {
		t.Errorf("snapshot PID was signaled: running=%v error=%v", running, err)
	}

	children.mu.Lock()
	waiting := len(children.waiting)
	children.mu.Unlock()

	if waiting != 0 {
		t.Errorf("stale snapshot registrations: %d", waiting)
	}

	data, err := os.ReadFile(filepath.Join(group, "cgroup.kill"))
	if err != nil || string(data) != "1" {
		t.Errorf("cgroup kill: %q %v", data, err)
	}

	if _, err := console.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("console: %v", err)
	}
}

func processRunning(pid int) (bool, error) {
	waited, err := unix.Wait4(pid, nil, unix.WNOHANG, nil)
	if err != nil {
		return false, fmt.Errorf("check child exit: %w", err)
	}

	return waited == 0, nil
}

func TestProcessRunningRejectsZombie(t *testing.T) {
	t.Parallel()

	process, err := os.StartProcess(
		"/bin/sh",
		[]string{"sh", "-c", "exit 0"},
		&os.ProcAttr{Files: []*os.File{os.Stdin, os.Stdout, os.Stderr}},
	)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _, _ = process.Wait() }()

	deadline := time.Now().Add(time.Second)

	for {
		running, err := processRunning(process.Pid)
		if err != nil {
			t.Fatal(err)
		}

		if !running {
			return
		}

		if time.Now().After(deadline) {
			t.Fatal("zombie accepted as running")
		}

		time.Sleep(time.Millisecond)
	}
}

func TestAbortWaitsForCgroupExit(t *testing.T) {
	t.Parallel()
	group := t.TempDir()

	events := filepath.Join(group, "cgroup.events")
	if err := os.WriteFile(events, []byte("populated 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	exited := make(chan error, 1)

	go func() {
		deadline := time.Now().Add(time.Second)

		for {
			if data, _ := os.ReadFile(filepath.Join(group, "cgroup.kill")); string(data) == "1" {
				break
			}

			if time.Now().After(deadline) {
				exited <- errors.New("kill was not requested")
				return
			}

			time.Sleep(time.Millisecond)
		}

		time.Sleep(50 * time.Millisecond)

		exited <- os.WriteFile(events, []byte("populated 0\n"), 0o600)
	}()

	defer func() {
		if err := <-exited; err != nil {
			t.Error(err)
		}
	}()

	launch := &execLaunch{group: group, cleanup: func() {}}
	if err := launch.abort(); err != nil {
		t.Fatal(err)
	}

	empty, err := execGroupEmpty(group)
	if err != nil || !empty {
		t.Fatalf("abort returned before cgroup exit: empty=%v error=%v", empty, err)
	}
}

func TestEmptyExecGroupRemovesNestedDirectories(t *testing.T) {
	t.Parallel()

	group := filepath.Join(t.TempDir(), "exec-nested")
	if err := os.MkdirAll(filepath.Join(group, "child", "grandchild"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := removeEmptyExecGroup(group); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(group); !os.IsNotExist(err) {
		t.Fatalf("empty nested group remains: %v", err)
	}
}

func TestDeferredExecResourcesAreSwept(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "exec-repair")

	group := filepath.Join(t.TempDir(), "exec-repair")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(group, 0o700); err != nil {
		t.Fatal(err)
	}

	events := filepath.Join(group, "cgroup.events")
	if err := os.WriteFile(events, []byte("populated 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	deleted := false

	cleanup := func() error { deleted = true; return nil }
	if err := cleanupExecResource(dir, group, cleanup); err != nil {
		t.Fatal(err)
	}

	if deleted {
		t.Fatal("deleted populated container")
	}

	if _, err := os.Stat(dir); err != nil {
		t.Fatal("removed pending bundle", err)
	}

	if err := os.Remove(events); err != nil {
		t.Fatal(err)
	}

	if err := cleanupExecResource(dir, group, cleanup); err != nil {
		t.Fatal(err)
	}

	if !deleted {
		t.Fatal("sweep abandoned deferred container cleanup")
	}

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("pending bundle retained: %v", err)
	}
}

func TestStopExecWaitsForDeferredResources(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	group := filepath.Join(root, "exec-delayed")
	bundle := filepath.Join(t.TempDir(), "bundle")

	state := filepath.Join(t.TempDir(), "state")
	for _, dir := range []string{group, bundle, state} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	events := filepath.Join(group, "cgroup.events")
	if err := os.WriteFile(events, []byte("populated 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	exited := make(chan error, 1)

	go func() {
		deadline := time.Now().Add(time.Second)

		for {
			if data, _ := os.ReadFile(filepath.Join(group, "cgroup.kill")); string(data) == "1" {
				break
			}

			if time.Now().After(deadline) {
				exited <- errors.New("kill not requested")
				return
			}

			time.Sleep(time.Millisecond)
		}

		time.Sleep(50 * time.Millisecond)
		// Ordinary files represent cgroup controls in this filesystem regression.
		exited <- errors.Join(os.Remove(filepath.Join(group, "cgroup.kill")), os.Remove(events))
	}()

	defer func() {
		if err := <-exited; err != nil {
			t.Error(err)
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	err := finishExecStop(ctx, func(context.Context) error {
		return cleanupExecResource(bundle, group, func() error { return os.Remove(state) })
	}, root)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{group, bundle, state} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("stop returned with retained resource %s: %v", path, err)
		}
	}
}

func TestStopExecReportsDeferredGroupDeadline(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	group := filepath.Join(root, "exec-stuck")
	if err := os.Mkdir(group, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(group, "cgroup.events"), []byte("populated 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	err := finishExecStop(ctx, func(context.Context) error { return nil }, root)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stop accepted a surviving group: %v", err)
	}
}

func TestStopExecKillsBothRootsBeforeWaiting(t *testing.T) {
	t.Parallel()
	roots := []string{t.TempDir(), t.TempDir()}

	groups := make([]string, 0, len(roots))
	for _, root := range roots {
		group := filepath.Join(root, "exec-pending")
		if err := os.Mkdir(group, 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(group, "cgroup.events"), []byte("populated 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		groups = append(groups, group)
	}

	released := make(chan error, 1)

	go func() {
		deadline := time.Now().Add(2 * time.Second)

		for {
			allKilled := true

			for _, group := range groups {
				data, _ := os.ReadFile(filepath.Join(group, "cgroup.kill"))
				if string(data) != "1" {
					allKilled = false
				}
			}

			if allKilled {
				break
			}

			if time.Now().After(deadline) {
				released <- errors.New("both kill requests were not queued")
				return
			}

			time.Sleep(time.Millisecond)
		}

		var result error
		for _, group := range groups {
			result = errors.Join(
				result,
				os.Remove(filepath.Join(group, "cgroup.kill")),
				os.Remove(filepath.Join(group, "cgroup.events")),
			)
		}

		released <- result
	}()

	defer func() {
		if err := <-released; err != nil {
			t.Error(err)
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	if err := finishExecStop(ctx, func(context.Context) error { return nil }, roots...); err != nil {
		t.Fatalf("stop waited before both kills: %v", err)
	}

	for _, group := range groups {
		if _, err := os.Stat(group); !os.IsNotExist(err) {
			t.Errorf("stop retained group: %v", err)
		}
	}
}
