package workload

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
	"golang.org/x/sys/unix"
)

const containerID = "workload"

// Exec starts an independent command without changing the primary workload disposition.
func (s *Supervisor) Exec(ctx context.Context, request proto.ExecRequest, files []*os.File) (*Execution, error) {
	s.operation.Lock()
	defer s.operation.Unlock()

	if !s.initialized || s.Status().State != stateRunning {
		return nil, errors.New("VM is not ready for exec")
	}

	if err := request.Validate(); err != nil {
		return nil, fmt.Errorf("exec request: %w", err)
	}

	if request.Shell {
		shell, err := s.imageShell()
		if err != nil {
			return nil, err
		}

		request.Argv = []string{shell}
	}

	dir, err := os.MkdirTemp(runtimeDirectory, "exec-")
	if err != nil {
		return nil, fmt.Errorf("create exec directory: %w", err)
	}

	args, cleanup, err := s.execArgs(dir, request)
	if err != nil {
		cleanup()
		return nil, err
	}

	s.children.mu.Lock()
	s.children.pending = make(map[int]ChildExit)

	s.children.mu.Unlock()
	defer func() { s.children.mu.Lock(); s.children.pending = nil; s.children.mu.Unlock() }()

	var (
		console  *os.File
		listener *net.UnixListener
		received chan consoleResult
	)

	if request.TTY {
		listener, err = net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "console"), Net: "unix"})
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("listen for exec console: %w", err)
		}

		_ = listener.SetDeadline(time.Now().Add(30 * time.Second))
		defer func() { _ = listener.Close() }()

		received = make(chan consoleResult, 1)

		go func() { file, err := receiveConsole(listener); received <- consoleResult{file, err} }()

		args = append(args[:len(args)-1], "--console-socket", filepath.Join(dir, "console"), args[len(args)-1])
	}

	if err := s.execCommand(ctx, dir, files, args...); err != nil {
		if listener != nil {
			_ = listener.Close()

			result := <-received
			if result.file != nil {
				_ = result.file.Close()
			}
		}

		cleanup()

		return nil, err
	}

	if received != nil {
		result := <-received
		if result.err != nil {
			cleanup()
			return nil, result.err
		}

		console = result.file
	}

	data, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("read exec PID: %w", err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		cleanup()
		return nil, errors.New("invalid exec PID")
	}

	execution, err := s.trackExecution(pid, console, cleanup)
	if err != nil && console != nil {
		_ = console.Close()
	}

	return execution, err
}

func (s *Supervisor) trackExecution(pid int, console *os.File, cleanup func()) (*Execution, error) {
	// The adoption window prevents the reaper from consuming this PID before pidfd_open.
	s.children.mu.Lock()
	fd, err := unix.PidfdOpen(pid, 0)
	s.children.mu.Unlock()

	if err != nil {
		cleanup()
		return nil, fmt.Errorf("open exec process handle: %w", err)
	}

	done := make(chan ChildExit, 1)
	exited := make(chan struct{})

	child := s.children.Watch(pid)
	go func() { result := <-child; done <- result; close(done); close(exited) }()

	execution := &Execution{Done: done, Exited: exited, Console: console, Resize: func(rows, cols uint16) error {
		if console == nil {
			return errors.New("exec has no terminal")
		}

		return unix.IoctlSetWinsize(
			int(console.Fd()),
			unix.TIOCSWINSZ,
			&unix.Winsize{Row: rows, Col: cols, Xpixel: 0, Ypixel: 0},
		)
	}, Signal: func(signal unix.Signal) error {
		err := unix.PidfdSendSignal(fd, signal, nil, unix.PIDFD_SIGNAL_PROCESS_GROUP)
		if errors.Is(err, unix.ESRCH) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("signal exec group: %w", err)
		}

		return nil
	}, Close: nil}

	s.mu.Lock()
	s.execs[execution] = struct{}{}
	s.mu.Unlock()

	execution.Close = func() {
		s.mu.Lock()
		delete(s.execs, execution)
		s.mu.Unlock()
		cleanup()

		if console != nil {
			_ = console.Close()
		}

		_ = unix.Close(fd)
	}

	return execution, nil
}

func (s *Supervisor) execCommand(parent context.Context, dir string, files []*os.File, args ...string) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()

	log := filepath.Join(dir, "crun.log")
	argv := append([]string{"crun", "--root", runtimeDirectory + "/crun", "--log", log}, args...)

	pid, done, err := s.children.Start("/crun", argv, files)
	if err != nil {
		return err
	}

	var result ChildExit
	select {
	case result = <-done:
	case <-ctx.Done():
		_ = s.children.Kill(pid, unix.SIGKILL)

		<-done

		return fmt.Errorf("exec crun: %w", ctx.Err())
	}

	if result.Code == 0 && result.Signal == "" {
		return nil
	}

	diagnostic, _ := os.ReadFile(log)

	return fmt.Errorf(
		"crun %s: exit %d %s: %s",
		args[0],
		result.Code,
		result.Signal,
		strings.TrimSpace(string(diagnostic)),
	)
}

type consoleResult struct {
	file *os.File
	err  error
}

func receiveConsole(listener *net.UnixListener) (*os.File, error) {
	conn, err := listener.AcceptUnix()
	if err != nil {
		return nil, fmt.Errorf("accept exec console: %w", err)
	}
	defer func() { _ = conn.Close() }()

	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	data := make([]byte, 4096)
	control := make([]byte, unix.CmsgSpace(4))

	_, n, flags, _, err := conn.ReadMsgUnix(data, control)
	if err != nil {
		return nil, fmt.Errorf("receive exec console: %w", err)
	}

	messages, err := unix.ParseSocketControlMessage(control[:n])
	if err != nil {
		return nil, fmt.Errorf("parse exec console: %w", err)
	}

	var descriptors []int

	for _, message := range messages {
		fds, err := unix.ParseUnixRights(&message)
		if err != nil {
			for _, fd := range descriptors {
				_ = unix.Close(fd)
			}

			return nil, fmt.Errorf("read console rights: %w", err)
		}

		descriptors = append(descriptors, fds...)
	}

	if len(descriptors) != 1 || flags&unix.MSG_CTRUNC != 0 {
		for _, fd := range descriptors {
			_ = unix.Close(fd)
		}

		return nil, errors.New("invalid exec console descriptor")
	}

	unix.CloseOnExec(descriptors[0])

	return os.NewFile(uintptr(descriptors[0]), "exec console"), nil
}

func (s *Supervisor) execArgs(dir string, request proto.ExecRequest) ([]string, func(), error) {
	cleanup := func() { _ = os.RemoveAll(dir) }

	bundle, err := Bundle(s.root, s.name, s.image, request.Argv)
	if err != nil {
		cleanup()
		return nil, cleanup, err
	}

	var config map[string]any
	if err := json.Unmarshal(bundle, &config); err != nil {
		cleanup()
		return nil, cleanup, fmt.Errorf("decode exec bundle: %w", err)
	}

	process, ok := config["process"].(map[string]any)
	if !ok {
		return nil, cleanup, errors.New("bundle has no process")
	}

	process["terminal"] = request.TTY
	process["consoleSize"] = map[string]uint16{"height": request.Rows, "width": request.Cols}

	encoded, err := json.Marshal(process)
	if err != nil {
		cleanup()
		return nil, cleanup, fmt.Errorf("encode exec process: %w", err)
	}

	processPath := filepath.Join(dir, "process.json")
	if err := os.WriteFile(processPath, encoded, 0o600); err != nil {
		cleanup()
		return nil, cleanup, fmt.Errorf("write exec process: %w", err)
	}

	args := []string{"exec", "--detach", "--pid-file", filepath.Join(dir, "pid"), "--process", processPath, containerID}
	if s.Status().Workload != stateRunning {
		id := filepath.Base(dir)

		linux, ok := config["linux"].(map[string]any)
		if !ok {
			return nil, cleanup, errors.New("bundle has no Linux settings")
		}

		linux["cgroupsPath"] = "/sbxr/" + id

		encoded, err := json.Marshal(config)
		if err != nil {
			cleanup()
			return nil, cleanup, fmt.Errorf("encode repair bundle: %w", err)
		}

		if err := os.WriteFile(filepath.Join(dir, "config.json"), encoded, 0o600); err != nil {
			cleanup()
			return nil, cleanup, fmt.Errorf("write repair bundle: %w", err)
		}

		args = []string{"run", "--detach", "--no-pivot", "--pid-file", filepath.Join(dir, "pid"), "--bundle", dir, id}
		cleanup = func() {
			_ = s.execCommand(
				context.Background(),
				dir,
				[]*os.File{os.Stdin, os.Stdout, os.Stderr},
				"delete",
				"--force",
				id,
			)
			_ = os.RemoveAll(dir)
		}
	}

	return args, cleanup, nil
}

func (s *Supervisor) imageShell() (string, error) {
	root, err := os.OpenRoot(s.root)
	if err != nil {
		return "", fmt.Errorf("open image root: %w", err)
	}
	defer func() { _ = root.Close() }()

	for _, shell := range []string{"/bin/bash", "/bin/sh"} {
		resolved, err := imagePath(root, shell)
		if err != nil {
			continue
		}

		info, err := root.Stat(resolved)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return shell, nil
		}
	}

	return "", fmt.Errorf("image has no executable shell; use sbxr vm exec %s -- CMD [ARG...]", s.name)
}
