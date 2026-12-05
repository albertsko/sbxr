package boot

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/guest/bootfiles"
	"golang.org/x/sys/unix"
)

const (
	systemPath   = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	procName     = "proc"
	formatAction = "format"
)

// Init prepares the guest filesystems and replaces PID 1 with systemd.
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

	rootSerial, dataSerial, mayFormat := bootParameters(string(cmdline))

	rootDisk, dataDisk, err := waitDisks(rootSerial, dataSerial)
	if err != nil {
		return err
	}

	if err := mountAt("/dev/"+rootDisk, "/sysroot", "ext4", unix.MS_RDONLY, ""); err != nil {
		return err
	}

	root, err := os.OpenRoot("/sysroot")
	if err != nil {
		return fmt.Errorf("open pristine root: %w", err)
	}
	defer closeReadOnly(root)

	if err := helperMounts(root); err != nil {
		return err
	}

	if err := prepareData(dataDisk, mayFormat); err != nil {
		return err
	}

	if err := mountDirectory(root, "sbxr/data", "/dev/"+dataDisk, "ext4", 0, ""); err != nil {
		return err
	}

	if err := persistentMounts(root); err != nil {
		return err
	}

	if err := installRuntime(root); err != nil {
		return err
	}

	if err := moveMounts(); err != nil {
		return err
	}

	if err := releaseInit(); err != nil {
		return err
	}

	return switchRoot()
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

func waitDisks(rootSerial, dataSerial string) (string, string, error) {
	deadline := time.Now().Add(5 * time.Second)

	for {
		root, data, err := findDisks("/sys/block", rootSerial, dataSerial)
		if !errors.Is(err, errDisksMissing) || !time.Now().Before(deadline) {
			return root, data, err
		}

		time.Sleep(100 * time.Millisecond)
	}
}

func helperMounts(root *os.Root) error {
	for _, name := range []string{"dev", procName, "sys"} {
		if err := mountDirectory(root, name, "/"+name, "", unix.MS_BIND, ""); err != nil {
			return err
		}
	}

	return nil
}

func prepareData(name string, mayFormat bool) error {
	sectors, err := os.ReadFile("/sys/block/" + name + "/size")
	if err != nil {
		return fmt.Errorf("read data disk size: %w", err)
	}

	size, err := sectorsToBytes(string(sectors))
	if err != nil {
		return err
	}

	disk, err := os.Open("/dev/" + name)
	if err != nil {
		return fmt.Errorf("open data disk: %w", err)
	}

	action, actionErr := dataAction(disk, size, mayFormat)
	if err := errors.Join(actionErr, disk.Close()); err != nil {
		return err
	}

	path, args := "/usr/sbin/e2fsck", []string{"-p", "/dev/" + name}
	if action == formatAction {
		path, args = "/usr/sbin/mke2fs", []string{"-q", "-t", "ext4", "-L", "sbxr-data", "/dev/" + name}
	}

	cmd := exec.Command(path, args...) //nolint:noctx // PID 1 waits for filesystem repair before any other work.
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	cmd.SysProcAttr.Chroot = "/sysroot"
	cmd.Dir = "/"
	cmd.Env = []string{systemPath}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr

	if err := filesystemToolStatus(action, cmd.Run()); err != nil {
		return fmt.Errorf("%s failed: %w", path, err)
	}

	return nil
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

func persistentMounts(root *os.Root) error {
	data, err := os.OpenRoot("/sysroot/sbxr/data")
	if err != nil {
		return fmt.Errorf("open mounted data: %w", err)
	}
	defer closeReadOnly(data)

	if err := prepareLayout(data); err != nil {
		return err
	}

	for _, name := range []string{"etc", "var"} {
		if err := mountOverlay(root, data, name); err != nil {
			return err
		}
	}

	for _, name := range []string{"docker", "containerd"} {
		if err := mountStore(root, data, name); err != nil {
			return err
		}
	}

	return nil
}

func installRuntime(root *os.Root) error {
	if err := mountDirectory(root, "run", "tmpfs", "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0755"); err != nil {
		return err
	}

	if err := os.Mkdir("/sysroot/run/sbxr", 0o755); err != nil { //nolint:gosec // Runtime payload is public.
		return fmt.Errorf("create runtime directory: %w", err)
	}

	if err := copyInit(); err != nil {
		return err
	}

	if err := bootfiles.Install("/sysroot/run"); err != nil {
		return fmt.Errorf("install runtime payload: %w", err)
	}

	for _, file := range []struct{ name, text string }{
		{"hostname", "sbxr\n"},
		{"resolv.conf", "nameserver 10.200.0.1\nnameserver fd00:5b58::1\n"},
	} {
		if err := installRuntimeFile(root, file.name, file.text); err != nil {
			return err
		}
	}

	return nil
}

func installRuntimeFile(root *os.Root, name, text string) error {
	//nolint:gosec // Public host settings.
	if err := os.WriteFile("/sysroot/run/sbxr/"+name, []byte(text), 0o644); err != nil {
		return fmt.Errorf("write runtime %s: %w", name, err)
	}

	return bindRuntimeFile(root, name)
}

func copyInit() error {
	source, err := os.Open("/init")
	if err != nil {
		return fmt.Errorf("open init executable: %w", err)
	}
	defer closeReadOnly(source)

	//nolint:gosec // The runtime payload must be executable by guest services.
	target, err := os.OpenFile("/sysroot/run/sbxr/sbxr-guest", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return fmt.Errorf("create runtime executable: %w", err)
	}

	_, copyErr := io.Copy(target, source)
	if err := errors.Join(copyErr, target.Close(), source.Close()); err != nil {
		return fmt.Errorf("copy runtime executable: %w", err)
	}

	return nil
}

func moveMounts() error {
	for _, name := range []string{"dev", "sys", procName} {
		if err := unix.Unmount("/sysroot/"+name, 0); err != nil {
			return fmt.Errorf("unbind helper %s: %w", name, err)
		}

		if err := mountAt("/"+name, "/sysroot/"+name, "", unix.MS_MOVE, ""); err != nil {
			return err
		}
	}

	return nil
}

func releaseInit() error {
	var oldFS unix.Statfs_t
	if err := unix.Statfs("/", &oldFS); err != nil {
		return fmt.Errorf("stat initramfs: %w", err)
	}

	if os.Getpid() != 1 || (oldFS.Type != unix.RAMFS_MAGIC && oldFS.Type != unix.TMPFS_MAGIC) {
		return errors.New("refusing to free init outside PID 1 ramfs/tmpfs")
	}

	var oldRoot, newRoot unix.Stat_t
	if err := unix.Stat("/", &oldRoot); err != nil {
		return fmt.Errorf("stat old root: %w", err)
	}

	if err := unix.Stat("/sysroot", &newRoot); err != nil {
		return fmt.Errorf("stat new root: %w", err)
	}

	if oldRoot.Dev == newRoot.Dev {
		return errors.New("new root is not a distinct mounted filesystem")
	}

	if err := os.Remove("/init"); err != nil {
		return fmt.Errorf("unlink initramfs executable: %w", err)
	}

	return nil
}

func switchRoot() error {
	if err := os.Chdir("/sysroot"); err != nil {
		return fmt.Errorf("enter new root: %w", err)
	}

	if err := mountAt(".", "/", "", unix.MS_MOVE, ""); err != nil {
		return err
	}

	if err := unix.Chroot("."); err != nil {
		return fmt.Errorf("chroot: %w", err)
	}

	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("enter root: %w", err)
	}

	if err := unix.Exec("/sbin/init", []string{"/sbin/init"}, []string{systemPath}); err != nil {
		return fmt.Errorf("exec systemd: %w", err)
	}

	return nil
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
