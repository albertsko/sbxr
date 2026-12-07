package workload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	runtimeDirectory = "/run/guest"
	execWorkloadRoot = "/sys/fs/cgroup/sbxr/workload"
	execRepairRoot   = "/sys/fs/cgroup/sbxr"
)

// Execution owns one command's exit notification, cgroup and resources.
type Execution struct {
	Done    <-chan ChildExit
	Exited  <-chan struct{}
	Console *os.File
	Resize  func(uint16, uint16) error
	Signal  func(unix.Signal) error
	Close   func()
}

func (s *Supervisor) stopExec(ctx context.Context) error {
	s.mu.Lock()

	active := make([]*Execution, 0, len(s.execs))
	for execution := range s.execs {
		active = append(active, execution)
		_ = execution.Signal(unix.SIGKILL)
	}
	s.mu.Unlock()

	// Stop sweeps owned resources too because Execution.Close waits for the operation lock that Stop holds.
	sweep := func(ctx context.Context) error {
		return s.sweepExecResources(ctx, nil, runtimeDirectory, execWorkloadRoot, execRepairRoot)
	}
	err := finishExecStop(ctx, sweep, execWorkloadRoot, execRepairRoot)

	for _, execution := range active {
		select {
		case <-execution.Exited:
		case <-ctx.Done():
			return errors.Join(err, fmt.Errorf("wait for exec groups: %w", ctx.Err()))
		}
	}

	return err
}

// execConsole owns terminal operations for one execution.
type execConsole struct {
	file   *os.File
	mu     sync.Mutex
	closed bool
}

func (console *execConsole) resize(rows, cols uint16) error {
	console.mu.Lock()
	defer console.mu.Unlock()

	if console.closed {
		return fmt.Errorf("resize console: %w", os.ErrClosed)
	}

	if console.file == nil {
		return fmt.Errorf("exec has no terminal")
	}

	raw, err := console.file.SyscallConn()
	if err != nil {
		return fmt.Errorf("access exec console: %w", err)
	}

	var resizeErr error

	if err := raw.Control(func(fd uintptr) {
		// #nosec G115 -- Unix file descriptors fit an int.
		resizeErr = unix.IoctlSetWinsize(
			int(fd),
			unix.TIOCSWINSZ,
			&unix.Winsize{Row: rows, Col: cols, Xpixel: 0, Ypixel: 0},
		)
	}); err != nil {
		return fmt.Errorf("access exec console: %w", err)
	}

	if resizeErr != nil {
		return fmt.Errorf("resize exec console: %w", resizeErr)
	}

	return nil
}

func (console *execConsole) close() {
	console.mu.Lock()
	defer console.mu.Unlock()

	if console.closed {
		return
	}

	console.closed = true
	if console.file != nil {
		_ = console.file.Close()
	}
}

func (s *Supervisor) imageShell() (string, error) {
	root, err := os.OpenRoot(s.root)
	if err != nil {
		return "", fmt.Errorf("open image root: %w", err)
	}
	defer func() { _ = root.Close() }()

	uid, gid, groups, err := identity(root, s.image.User)
	if err != nil {
		return "", err
	}

	for _, shell := range []string{"/bin/bash", "/bin/sh"} {
		resolved, err := imagePathAccess(
			root,
			shell,
			func(info os.FileInfo) bool { return executableBy(info, uid, gid, groups) },
		)
		if err != nil {
			continue
		}

		info, err := root.Stat(resolved)
		if err == nil && info.Mode().IsRegular() {
			return shell, nil
		}
	}

	return "", fmt.Errorf("image has no executable shell; use sbxr vm exec %s -- CMD [ARG...]", s.name)
}

func executableBy(info os.FileInfo, uid, gid uint64, groups []uint64) bool {
	mode := info.Mode().Perm()
	if uid == 0 {
		return info.IsDir() || mode&0o111 != 0
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}

	if uid == uint64(stat.Uid) {
		return mode&0o100 != 0
	}

	if gid == uint64(stat.Gid) || slices.Contains(groups, uint64(stat.Gid)) {
		return mode&0o010 != 0
	}

	return mode&0o001 != 0
}
