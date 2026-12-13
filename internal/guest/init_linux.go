package guest

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/proto"
)

// Run prepares the command root and serves the owner until poweroff.
func Run(logger *log.Logger) error {
	if os.Getpid() != 1 {
		return errors.New("sbxr-guest must run as PID 1")
	}

	if os.Args[0] == systemdHelper {
		return runSystemd()
	}

	if err := mount("devtmpfs", "/dev", "devtmpfs"); err != nil {
		return err
	}

	if err := console(logger); err != nil {
		return err
	}

	logger.Print("booted as PID 1")

	hello, err := prepare()
	if err != nil {
		return err
	}

	logger.Printf("ready disk=%t", hello.Disk)

	var s supervisor

	workloadState := "none"

	var forwarding bool

	go s.reapOrphans()

	for {
		conn, err := connect()
		if err != nil {
			logger.Print(err)
			time.Sleep(time.Second)

			continue
		}

		session := &sessionConn{ReadWriteCloser: conn, requestDone: false, pending: nil}

		req, err := handshake(session, hello)
		if err != nil {
			_ = conn.Close()

			logger.Print(err)
			time.Sleep(time.Second)

			continue
		}

		switch req.Op {
		case proto.OpStatus:
			var status proto.Response

			status.Workload = workloadState
			status.SSH = forwarding

			s.mu.Lock()
			if s.work != nil {
				status.Workload = "running"
			}
			s.mu.Unlock()

			info, err := os.Stat("/var/run/docker.sock")
			status.Docker = err == nil && info.Mode()&os.ModeSocket != 0
			reply(conn, status, logger)

			continue
		case "docker":
			go docker(session)

			continue
		case proto.OpStream:
			go s.stream(session, req.Args)

			continue
		case proto.OpLaunch:
			forwarding = configureAccess(&req, hello.Token, logger)

			res := s.launchRequest(req, logger)
			if len(req.Args) > 0 {
				workloadState = "exited"
			}

			if res.Error != "" {
				workloadState = "failed"
			}

			reply(conn, res, logger)

			continue
		case proto.OpStop:
			s.stop(5*time.Second, logger)
			unix.Sync()
			reply(conn, proto.Response{}, logger)

			return powerOff()
		}

		go s.serve(conn, req, logger)
	}
}

func powerOff() error {
	cmd := unix.LINUX_REBOOT_CMD_POWER_OFF
	if runtime.GOARCH == "amd64" {
		// libkrun's x86 machine exits on an i8042 reset, not an ACPI poweroff.
		cmd = unix.LINUX_REBOOT_CMD_RESTART
	}

	return fmt.Errorf("power off: %w", unix.Reboot(cmd))
}

func configureAccess(req *proto.Request, token string, logger *log.Logger) bool {
	if len(req.CA) > 0 {
		if err := trustBootCA(req); err != nil {
			logger.Printf("HTTPS credentials unavailable: %v", err)
		}
	}

	if !req.SSH {
		return false
	}

	path, err := startSSH(token)
	if err != nil {
		logger.Printf("SSH agent unavailable: %v", err)
		return false
	}

	req.Env = append(req.Env, "SSH_AUTH_SOCK="+path)

	return true
}

func (s *supervisor) launchRequest(req proto.Request, logger *log.Logger) proto.Response {
	var res proto.Response

	if req.Hostname != "" {
		if err := unix.Sethostname([]byte(req.Hostname)); err != nil {
			res.Error = "set hostname: " + err.Error()
			res.ExitCode = 1

			return res
		}
	}

	if err := s.launch(req, logger); err != nil {
		res.Error = err.Error()
		res.ExitCode = 1
	}

	return res
}

func console(logger *log.Logger) error {
	// devtmpfs can expose /dev/console before the virtio console is registered.
	deadline := time.Now().Add(5 * time.Second)
	fd, err := unix.Open("/dev/console", unix.O_RDWR, 0)
	initial := err

	for consolePending(err) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)

		fd, err = unix.Open("/dev/console", unix.O_RDWR, 0)
	}

	if err != nil {
		return fmt.Errorf("open console: %w", err)
	}

	for target := range 3 {
		if fd != target {
			if err := unix.Dup3(fd, target, 0); err != nil {
				return fmt.Errorf("attach console: %w", err)
			}
		}
	}

	if fd > 2 {
		_ = unix.Close(fd)
	}

	if initial != nil {
		logger.Printf("console became available after %v", initial)
	}

	return nil
}

func consolePending(err error) bool {
	return errors.Is(err, unix.ENODEV) || errors.Is(err, unix.ENXIO) ||
		errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EAGAIN)
}

func mount(source, path, fs string) error {
	if err := os.Mkdir(path, 0o755); err != nil && !errors.Is(err, os.ErrExist) { //nolint:gosec // System mount points must be traversable by all users.
		return fmt.Errorf("create %s: %w", path, err)
	}

	if err := unix.Mount(source, path, fs, 0, ""); err != nil {
		return fmt.Errorf("mount %s on %s: %w", source, path, err)
	}

	return nil
}

func prepare() (proto.Hello, error) {
	var hello proto.Hello

	if err := mount("proc", "/proc", "proc"); err != nil {
		return hello, err
	}

	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return hello, fmt.Errorf("read kernel parameters: %w", err)
	}

	hello.Token, err = bootToken(string(cmdline))
	if err != nil {
		return hello, err
	}

	if _, err := os.Stat("/dev/vda"); err == nil {
		if err := diskRoot(); err != nil {
			return hello, err
		}

		hello.Disk = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return hello, fmt.Errorf("check /dev/vda: %w", err)
	}

	if err := mount("devpts", "/dev/pts", "devpts"); err != nil {
		return hello, err
	}

	if err := mount("sysfs", "/sys", "sysfs"); err != nil {
		return hello, err
	}

	if err := mount("tmpfs", "/run", "tmpfs"); err != nil {
		return hello, err
	}

	if err := configureNetwork(); err != nil {
		return hello, fmt.Errorf("configure network: %w", err)
	}

	if err := os.Setenv("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"); err != nil {
		return hello, fmt.Errorf("set PATH: %w", err)
	}

	return hello, nil
}

func diskRoot() error {
	if err := mount("/dev/vda", "/rootfs", "ext4"); err != nil {
		return err
	}

	if err := unix.Chroot("/rootfs"); err != nil {
		return fmt.Errorf("enter disk root: %w", err)
	}

	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("change to disk root: %w", err)
	}

	if err := mount("devtmpfs", "/dev", "devtmpfs"); err != nil {
		return err
	}

	return mount("proc", "/proc", "proc")
}

func connect() (*os.File, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open vsock: %w", err)
	}

	addr := &unix.SockaddrVM{}
	addr.CID = unix.VMADDR_CID_HOST
	addr.Port = proto.Port

	if err := unix.Connect(fd, addr); err != nil {
		_ = unix.Close(fd)

		return nil, fmt.Errorf("connect to owner: %w", err)
	}

	// Let Close interrupt the read that watches for owner disconnect.
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)

		return nil, fmt.Errorf("configure vsock: %w", err)
	}

	return os.NewFile(uintptr(fd), "vsock"), nil
}

func (s *supervisor) reapOrphans() {
	exits := make(chan os.Signal, 1)
	signal.Notify(exits, unix.SIGCHLD)

	for range exits {
		s.reap()
	}
}

func (s *supervisor) reap() {
	// Wait4(-1) could steal an exit status from a concurrent Cmd.Wait.
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 || s.children[pid] {
			continue
		}

		_, _ = unix.Wait4(pid, nil, unix.WNOHANG, nil)
	}
}
