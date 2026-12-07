package workload

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

	if err := errors.Join(s.sweepExecResources(ctx),
		sweepExecGroups(ctx, "/sys/fs/cgroup/sbxr/workload", false),
		sweepExecGroups(ctx, "/sys/fs/cgroup/sbxr", false)); err != nil {
		return nil, err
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

	group := "/sys/fs/cgroup/sbxr/" + filepath.Base(dir)
	if args[0] == "exec" {
		group = "/sys/fs/cgroup/sbxr/workload/" + filepath.Base(dir)
		if err := os.Mkdir(group, 0o700); err != nil {
			cleanup()
			return nil, fmt.Errorf("create exec group: %w", err)
		}

		args = append(args[:len(args)-1], "--cgroup", filepath.Base(dir), containerID)
	}

	cleanup = func() { _ = s.cleanupExecDirectory(context.Background(), dir) }
	launch := &execLaunch{
		pidPath:  filepath.Join(dir, "pid"),
		children: s.children,
		group:    group,
		console:  nil,
		cleanup:  cleanup,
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

		return nil, errors.Join(err, launch.abort())
	}

	if received != nil {
		result := <-received
		if result.err != nil {
			return nil, errors.Join(result.err, launch.abort())
		}

		console = result.file
	}

	launch.console = console

	return launch.finish(
		filepath.Join(dir, "pid"),
		func(pid int, console *os.File, cleanup func()) (*Execution, error) {
			return s.trackExecution(pid, console, group, cleanup)
		},
	)
}

func (s *Supervisor) trackExecution(pid int, console *os.File, group string, cleanup func()) (*Execution, error) {
	done := make(chan ChildExit, 1)
	exited := make(chan struct{})

	child := s.children.Watch(pid)
	go func() { result := <-child; _ = removeEmptyExecGroup(group); done <- result; close(done); close(exited) }()

	terminal := &execConsole{file: console, mu: sync.Mutex{}, closed: false}
	execution := &Execution{
		Done:    done,
		Exited:  exited,
		Console: console,
		Resize:  terminal.resize,
		Signal: func(signal unix.Signal) error {
			if signal == unix.SIGKILL {
				return killExecGroup(group)
			}

			return s.children.KillRegistered(pid, child, signal)
		},
		Close: nil,
	}

	s.mu.Lock()
	s.execs[execution] = struct{}{}
	s.mu.Unlock()

	execution.Close = func() {
		s.mu.Lock()
		delete(s.execs, execution)
		s.mu.Unlock()
		s.operation.Lock()
		cleanup()
		s.operation.Unlock()

		terminal.close()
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

	if err := unix.SetNonblock(descriptors[0], true); err != nil {
		_ = unix.Close(descriptors[0])
		return nil, fmt.Errorf("configure exec console: %w", err)
	}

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
	}

	return args, cleanup, nil
}

// sweepExecResources owns bundles retained while descendants are still running.
func (s *Supervisor) sweepExecResources(ctx context.Context) error {
	entries, err := os.ReadDir(runtimeDirectory)
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("list exec bundles: %w", err)
	}

	var result error

	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "exec-") {
			result = errors.Join(result, s.cleanupExecDirectory(ctx, filepath.Join(runtimeDirectory, entry.Name())))
		}
	}

	return result
}

func (s *Supervisor) cleanupExecDirectory(ctx context.Context, dir string) error {
	id := filepath.Base(dir)
	group := "/sys/fs/cgroup/sbxr/workload/" + id
	_, err := os.Stat(filepath.Join(dir, "config.json"))

	repair := err == nil
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("inspect exec bundle: %w", err)
	}

	if repair {
		group = "/sys/fs/cgroup/sbxr/" + id
	}

	return cleanupExecResource(dir, group, func() error {
		if !repair {
			return nil
		}

		if _, err := os.Stat(filepath.Join(runtimeDirectory, "crun", id)); os.IsNotExist(err) {
			return nil
		} else if err != nil {
			return fmt.Errorf("inspect exec runtime state: %w", err)
		}

		return s.execCommand(ctx, dir, []*os.File{os.Stdin, os.Stdout, os.Stderr}, "delete", id)
	})
}
