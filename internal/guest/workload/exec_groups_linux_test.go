package workload

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	execTestName = "exec.test"
	execTreeFlag = "-test.run=^TestExecCgroupTree$"
)

func TestExecCgroupIdle(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_EXEC_CGROUP_TEST") != "1" {
		t.Skip("requires VM cgroup fixture")
	}

	NewChildren(t.Context(), true)

	select {}
}

func TestExecCgroupTree(t *testing.T) {
	t.Parallel()

	depthText := os.Getenv("SBXR_EXEC_TREE_DEPTH")
	if depthText == "" {
		t.Skip("subprocess helper")
	}

	depth, err := strconv.Atoi(depthText)
	if err != nil {
		t.Fatal(err)
	}

	dir := os.Getenv("SBXR_EXEC_TREE_DIR")

	if depth > 0 {
		environment := os.Environ()
		for i, value := range environment {
			if strings.HasPrefix(value, "SBXR_EXEC_TREE_DEPTH=") {
				environment[i] = "SBXR_EXEC_TREE_DEPTH=" + strconv.Itoa(depth-1)
			}
		}

		process, err := os.StartProcess(
			"/exec.test",
			[]string{execTestName, execTreeFlag},
			&os.ProcAttr{
				Env: environment, Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
			},
		)
		if err != nil {
			t.Fatal(err)
		}

		_ = process.Release()
	}

	if err := os.WriteFile(filepath.Join(dir, depthText), fmt.Appendf(nil, "%d", os.Getpid()), 0o600); err != nil {
		t.Fatal(err)
	}

	for {
		if _, err := os.Stat(filepath.Join(dir, "exit")); err == nil {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}
}

//nolint:paralleltest // These tests sweep the same delegated cgroup root.
func TestExecCgroupAbortTreeAndSweep(t *testing.T) {
	if os.Getenv("SBXR_EXEC_CGROUP_TEST") != "1" {
		t.Skip("requires VM cgroup fixture")
	}

	root := "/sys/fs/cgroup"

	group := filepath.Join(root, "exec-abort-fixture")
	if err := os.Mkdir(group, 0o700); err != nil {
		t.Fatal(err)
	}

	defer func() {
		_ = os.WriteFile(filepath.Join(group, "cgroup.kill"), []byte("1"), 0o600)
		_ = os.Remove(group)
	}()

	file, err := os.Open(group)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	dir := t.TempDir()

	process, err := os.StartProcess("/exec.test", []string{execTestName, execTreeFlag}, &os.ProcAttr{
		Env: append(os.Environ(), "SBXR_EXEC_TREE_DEPTH=2", "SBXR_EXEC_TREE_DIR="+dir),
		Files: []*os.File{
			os.Stdin,
			os.Stdout,
			os.Stderr,
		},
		Sys: &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(file.Fd())},
	})
	if err != nil {
		t.Fatal(err)
	}

	pid := process.Pid
	_ = process.Release()
	children := NewChildren(t.Context(), false)

	for depth := range 3 {
		deadline := time.Now().Add(5 * time.Second)

		for {
			if _, err := os.Stat(filepath.Join(dir, strconv.Itoa(depth))); err == nil {
				break
			}

			if time.Now().After(deadline) {
				t.Fatal("tree did not start")
			}

			time.Sleep(time.Millisecond)
		}
	}

	pidPath := filepath.Join(dir, "pid")
	if err := os.WriteFile(pidPath, fmt.Appendf(nil, "%d", pid), 0o600); err != nil {
		t.Fatal(err)
	}

	launch := &execLaunch{children: children, group: group, cleanup: func() {}}
	injected := errors.New("registration failed")

	_, err = launch.finish(pidPath, func(int, *os.File, func()) (*Execution, error) { return nil, injected })
	if !errors.Is(err, injected) || err.Error() != injected.Error() {
		t.Errorf("abort: %v", err)
	}

	children.mu.Lock()
	waiting := len(children.waiting)
	children.mu.Unlock()

	if waiting != 0 {
		t.Errorf("stale descendants: %d", waiting)
	}

	data, err := os.ReadFile(filepath.Join(group, "cgroup.procs"))
	if err != nil || len(data) != 0 {
		t.Fatalf("surviving exec members: %q %v", data, err)
	}

	if err := sweepExecGroups(t.Context(), false, nil, root); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(group); !os.IsNotExist(err) {
		t.Fatalf("empty exec cgroup remains: %v", err)
	}

	if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
		t.Fatalf("direct child not reaped: %v", err)
	}
}

//nolint:paralleltest // These tests sweep the same delegated cgroup root.
func TestExecCgroupNaturalExitSweep(t *testing.T) {
	if os.Getenv("SBXR_EXEC_CGROUP_TEST") != "1" {
		t.Skip("requires VM cgroup fixture")
	}

	root := "/sys/fs/cgroup"

	group := filepath.Join(root, "exec-natural-fixture")
	if err := os.Mkdir(group, 0o700); err != nil {
		t.Fatal(err)
	}

	defer func() {
		_ = os.WriteFile(filepath.Join(group, "cgroup.kill"), []byte("1"), 0o600)
		_ = os.Remove(group)
	}()

	file, err := os.Open(group)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	dir := t.TempDir()
	children := NewChildren(t.Context(), false)

	_, done, err := children.StartProcess(
		"/exec.test",
		[]string{execTestName, execTreeFlag},
		&os.ProcAttr{
			Env: append(os.Environ(), "SBXR_EXEC_TREE_DEPTH=0", "SBXR_EXEC_TREE_DIR="+dir),
			Files: []*os.File{
				os.Stdin,
				os.Stdout,
				os.Stderr,
			},
			Sys: &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(file.Fd())},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := sweepExecGroups(t.Context(), false, nil, root); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(group); err != nil {
		t.Fatalf("populated group removed: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "exit"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	select {
	case result := <-done:
		if result.Code != 0 {
			t.Fatalf("child exit: %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("child did not exit")
	}

	if err := sweepExecGroups(t.Context(), false, nil, root); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(group); !os.IsNotExist(err) {
		t.Fatalf("empty exec cgroup remains: %v", err)
	}
}

func TestPrelaunchSweepPreservesOwnedResources(t *testing.T) {
	t.Parallel()
	supervisor := New(t.TempDir(), nil)
	bundles, workloadRoot, repairRoot := t.TempDir(), t.TempDir(), t.TempDir()

	release := supervisor.owners.claim("exec-owned")
	defer release()

	for _, root := range []string{bundles, workloadRoot, repairRoot} {
		for _, name := range []string{"exec-owned", "exec-abandoned"} {
			if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := supervisor.sweepBeforeExec(t.Context(), bundles, workloadRoot, repairRoot); err != nil {
		t.Fatal(err)
	}

	for _, root := range []string{bundles, workloadRoot, repairRoot} {
		if _, err := os.Stat(filepath.Join(root, "exec-owned")); err != nil {
			t.Fatalf("owned resource removed: %v", err)
		}

		if _, err := os.Stat(filepath.Join(root, "exec-abandoned")); !os.IsNotExist(err) {
			t.Fatalf("abandoned resource remains: %v", err)
		}
	}

	release()

	if err := supervisor.sweepBeforeExec(t.Context(), bundles, workloadRoot, repairRoot); err != nil {
		t.Fatal(err)
	}

	for _, root := range []string{bundles, workloadRoot, repairRoot} {
		if _, err := os.Stat(filepath.Join(root, "exec-owned")); !os.IsNotExist(err) {
			t.Fatalf("released resource remains: %v", err)
		}
	}
}
