package workload

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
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
	// Signal 0 checks the unrelated process without changing its state.
	if err := process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("snapshot PID was signaled: %v", err)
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
