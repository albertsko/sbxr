package boot

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/guest/install"
	"golang.org/x/sys/unix"
)

const (
	procName     = "proc"
	formatAction = "format"
)

// Init prepares the guest filesystems and installs or mounts the persistent disk.
func Init() error {
	if os.Getpid() != 1 {
		return errors.New("guest init requires PID 1")
	}

	if err := earlyConsole(); err != nil {
		return err
	}

	if err := initialMounts(); err != nil {
		return err
	}

	if err := consoleStdio(); err != nil {
		return err
	}

	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return fmt.Errorf("read kernel command line: %w", err)
	}

	mode, err := bootMode(string(cmdline))
	if err != nil {
		return err
	}

	deadline := time.Now().Add(5 * time.Second)

	for {
		_, err := os.Stat("/dev/vda")
		if err == nil {
			break
		}

		if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
			return fmt.Errorf("wait for VM disk: %w", err)
		}

		time.Sleep(10 * time.Millisecond)
	}

	if mode == "install" {
		if err := install.Disk(); err != nil {
			return fmt.Errorf("install disk: %w", err)
		}

		return nil
	}

	return mountAt("/dev/vda", "/sysroot", "ext4", 0, "")
}

func earlyConsole() error {
	if err := os.MkdirAll("/dev", 0o755); err != nil { //nolint:gosec // System mount points are world traversable.
		return fmt.Errorf("create early /dev: %w", err)
	}

	err := unix.Mknod("/dev/console", unix.S_IFCHR|0o600, 0x501) // Linux console device 5:1.
	if err != nil && !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("create early console: %w", err)
	}

	return consoleStdio()
}

func consoleStdio() error {
	console, err := os.OpenFile("/dev/console", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return fmt.Errorf("open console: %w", err)
	}
	defer closeReadOnly(console)

	for fd := range 3 {
		if err := unix.Dup2(int(console.Fd()), fd); err != nil {
			return fmt.Errorf("attach console fd %d: %w", fd, err)
		}
	}

	return nil
}

func initialMounts() error {
	for _, name := range []string{"/proc", "/sys", "/dev", "/sysroot"} {
		if err := os.MkdirAll(name, 0o755); err != nil { //nolint:gosec // System mount points are world traversable.
			return fmt.Errorf("create mount point %s: %w", name, err)
		}
	}

	if err := mountAt("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return err
	}

	for _, fs := range []struct{ name, kind string }{
		{"/proc", procName}, {"/sys", "sysfs"}, {"/dev", "devtmpfs"},
	} {
		if err := mountAt(fs.kind, fs.name, fs.kind, 0, ""); err != nil {
			return err
		}
	}

	return nil
}

func bootParameters(line string) (root, data string, mayFormat bool) {
	root, data = "sbxr-root", "sbxr-data"

	for field := range strings.FieldsSeq(line) {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "sbxr.root":
			root = value
		case "sbxr.data":
			data = value
		case "sbxr.data_init":
			mayFormat = value == "blank"
		}
	}

	return root, data, mayFormat
}

func filesystemToolStatus(action string, err error) error {
	if err == nil {
		return nil
	}

	exit, ok := errors.AsType[*exec.ExitError](err)
	if action == "check" && ok && exit.Exited() {
		return checkStatus(exit.ExitCode())
	}

	return err
}

// Stop syncs and stops the guest after a fatal PID 1 error. It never returns.
func Stop() {
	unix.Sync()

	command := unix.LINUX_REBOOT_CMD_POWER_OFF
	if runtime.GOARCH == "amd64" {
		command = unix.LINUX_REBOOT_CMD_RESTART
	}

	_ = unix.Reboot(command)

	for {
		time.Sleep(time.Hour)
	}
}
