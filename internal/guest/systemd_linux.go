package guest

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	systemdHelper = "sbxr-systemd"
	cgroupRoot    = "/sys/fs/cgroup"
)

func isSystemd(cmd *exec.Cmd) bool {
	path := cmd.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(cmd.Dir, path)
	}

	// Ubuntu's /sbin/init links to systemd. Other images may use BusyBox.
	target, err := filepath.EvalSymlinks(path)

	return err == nil && filepath.Base(target) == "systemd"
}

func (s *supervisor) startWorkload(cmd *exec.Cmd, w *workload, stop string) error {
	if !isSystemd(cmd) {
		return s.start(cmd)
	}

	if stop == "" {
		w.signal = 37 // SIGRTMIN+3 requests a clean halt. SIGTERM reexecutes systemd.
	}

	w.enter = enterSystemd

	r, status, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create systemd launch pipe: %w", err)
	}
	defer func() { _ = r.Close() }()

	// /proc/self/exe still refers to the static supervisor after diskRoot.
	cmd.Args = append([]string{systemdHelper, cmd.Path}, cmd.Args...)
	cmd.Path = "/proc/self/exe"
	cmd.ExtraFiles = []*os.File{status}
	cmd.SysProcAttr.Cloneflags = unix.CLONE_NEWPID | unix.CLONE_NEWNS
	cmd.SysProcAttr.Setpgid = false
	cmd.Env = append(cmd.Env, "container=sbxr")

	err = s.start(cmd)
	_ = status.Close()

	if err != nil {
		return err
	}

	// Successful exec closes the pipe. Report setup failures as launch errors.
	msg, err := io.ReadAll(r)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = s.wait(cmd)

		return fmt.Errorf("read systemd launch status: %w", err)
	}

	if len(msg) != 0 {
		_ = s.wait(cmd)

		return errors.New(string(msg))
	}

	return nil
}

func runSystemd() error {
	runtime.LockOSThread()

	unix.CloseOnExec(3)

	status := os.NewFile(3, "launch")
	err := execSystemd()
	_, _ = fmt.Fprint(status, err)

	return err
}

func execSystemd() error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("isolate systemd mounts: %w", err)
	}

	if err := unix.Unmount("/proc", unix.MNT_DETACH); err != nil {
		return fmt.Errorf("detach supervisor proc: %w", err)
	}

	if err := mount("proc", "/proc", "proc"); err != nil {
		return err
	}

	if err := delegateCgroup(); err != nil {
		return err
	}

	// The guest kernel has CONFIG_MODULES=n. Let systemd skip units that require module loading.
	if err := unix.Prctl(unix.PR_CAPBSET_DROP, unix.CAP_SYS_MODULE, 0, 0, 0); err != nil {
		return fmt.Errorf("drop systemd module loading capability: %w", err)
	}

	return fmt.Errorf("exec systemd: %w", unix.Exec(os.Args[1], os.Args[2:], os.Environ()))
}

func delegateCgroup() error {
	if err := mount("cgroup2", cgroupRoot, "cgroup2"); err != nil {
		return err
	}

	controllers, err := os.ReadFile(cgroupRoot + "/cgroup.controllers")
	if err != nil {
		return fmt.Errorf("read cgroup controllers: %w", err)
	}

	for controller := range strings.FieldsSeq(string(controllers)) {
		if err := os.WriteFile(cgroupRoot+"/cgroup.subtree_control", []byte("+"+controller), 0o600); err != nil {
			return fmt.Errorf("delegate %s controller: %w", controller, err)
		}
	}

	const group = cgroupRoot + "/sbxr"
	if err := os.Mkdir(group, 0o755); err != nil && !errors.Is(err, os.ErrExist) { //nolint:gosec // All services need to traverse the cgroup root.
		return fmt.Errorf("create systemd cgroup: %w", err)
	}

	if err := os.WriteFile(group+"/cgroup.procs", []byte("0"), 0o600); err != nil {
		return fmt.Errorf("enter systemd cgroup: %w", err)
	}

	// A cgroup namespace takes the caller's current group as its root.
	if err := unix.Unshare(unix.CLONE_NEWCGROUP); err != nil {
		return fmt.Errorf("isolate systemd cgroup: %w", err)
	}

	if err := unix.Unmount(cgroupRoot, 0); err != nil {
		return fmt.Errorf("detach root cgroup: %w", err)
	}

	return mount("cgroup2", cgroupRoot, "cgroup2")
}

func enterSystemd(init *os.Process, cmd *exec.Cmd) error {
	// Discard the thread on return. Never move a reusable supervisor thread
	// into a workload namespace or change the supervisor's shared root.
	done := make(chan error, 1)

	go func() {
		runtime.LockOSThread()

		done <- startInSystemd(init, cmd)
	}()

	return <-done
}

func startInSystemd(init *os.Process, cmd *exec.Cmd) error {
	// Use the disk root from the target mount tree, not the supervisor's.
	root, err := os.Open(fmt.Sprintf("/proc/%d/root", init.Pid))
	if err != nil {
		return fmt.Errorf("open disk root: %w", err)
	}
	defer func() { _ = root.Close() }()

	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		return fmt.Errorf("isolate exec root: %w", err)
	}

	var joinErr error

	if err := init.WithHandle(func(fd uintptr) {
		joinErr = unix.Setns(int(fd), unix.CLONE_NEWPID|unix.CLONE_NEWNS|unix.CLONE_NEWCGROUP)
	}); err != nil {
		return fmt.Errorf("access systemd process: %w", err)
	}

	if joinErr != nil {
		return fmt.Errorf("enter systemd namespaces: %w", joinErr)
	}

	// setns resets the root to the mount namespace's root (the initramfs).
	if err := root.Chdir(); err != nil {
		return fmt.Errorf("return to disk root: %w", err)
	}

	cmd.SysProcAttr.Chroot = "."
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start in systemd namespaces: %w", err)
	}

	return nil
}
