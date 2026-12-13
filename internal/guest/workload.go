package guest

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/proto"
)

type profile struct {
	dir  string
	env  []string
	cred *syscall.Credential
}

type workload struct {
	process *os.Process
	signal  syscall.Signal
	done    chan struct{}
	enter   func(*os.Process, *exec.Cmd) error
}

func credentials(spec string) (*syscall.Credential, error) {
	cred := &syscall.Credential{}
	name, group, _ := strings.Cut(spec, ":")

	var (
		account *user.User
		err     error
	)

	uid, parseErr := strconv.ParseUint(name, 10, 32)
	if parseErr != nil {
		account, err = user.Lookup(name)
	}

	if parseErr == nil {
		cred.Uid = uint32(uid)
		account, err = user.LookupId(name)

		var missing user.UnknownUserIdError
		if errors.As(err, &missing) || errors.Is(err, os.ErrNotExist) {
			err = nil // Numeric IDs do not require a passwd entry.
		}
	}

	if err != nil {
		return nil, fmt.Errorf("resolve user %q: %w", name, err)
	}

	if account != nil {
		uid, err := strconv.ParseUint(account.Uid, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("parse uid: %w", err)
		}

		cred.Uid = uint32(uid)

		if group == "" {
			group = account.Gid
		}
	}

	if group == "" {
		return cred, nil
	}

	gid, err := strconv.ParseUint(group, 10, 32)
	if err != nil {
		entry, err := user.LookupGroup(group)
		if err != nil {
			return nil, fmt.Errorf("resolve group %q: %w", group, err)
		}

		gid, err = strconv.ParseUint(entry.Gid, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("parse gid: %w", err)
		}
	}

	cred.Gid = uint32(gid)

	return cred, nil
}

func stopSignal(name string) (syscall.Signal, error) {
	if name == "" {
		return syscall.SIGTERM, nil
	}

	if n, err := strconv.Atoi(name); err == nil && n > 0 && n <= 64 {
		return syscall.Signal(n), nil
	}

	name = strings.TrimPrefix(strings.ToUpper(name), "SIG")
	if sig := unix.SignalNum("SIG" + name); sig != 0 {
		return sig, nil
	}

	// Linux userspace reserves real-time signals 32 and 33 for threads.
	if offset, ok := strings.CutPrefix(name, "RTMIN+"); ok {
		if n, err := strconv.Atoi(offset); err == nil && n >= 0 && n <= 30 {
			return syscall.Signal(34 + n), nil
		}
	}

	return 0, fmt.Errorf("unknown stop signal %q", name)
}

func settings(req proto.Request) (profile, error) {
	p := profile{dir: req.WorkingDir, env: req.Env, cred: nil}
	if p.dir == "" {
		p.dir = "/"
	}

	if !filepath.IsAbs(p.dir) {
		return profile{}, errors.New("working directory must be absolute")
	}

	if req.User != "" {
		cred, err := credentials(req.User)
		if err != nil {
			return profile{}, err
		}

		p.cred = cred
	}

	if _, ok := p.path(); !ok {
		p.env = append(p.env, "PATH="+os.Getenv("PATH"))
	}

	return p, nil
}

func (p profile) path() (string, bool) {
	for _, field := range slices.Backward(p.env) {
		if path, ok := strings.CutPrefix(field, "PATH="); ok {
			return path, true
		}
	}

	return "", false
}

func (p profile) command(ctx context.Context, args []string) *exec.Cmd {
	path := args[0]
	if dirs, ok := p.path(); ok && !strings.Contains(path, "/") {
		// CommandContext otherwise searches PID 1's PATH, not the image PATH.
		path = ""

		for dir := range strings.SplitSeq(dirs, ":") {
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(p.dir, dir)
			}

			if found, err := exec.LookPath(filepath.Join(dir, args[0])); err == nil {
				path = found

				break
			}
		}
	}

	cmd := exec.CommandContext(ctx, path, args[1:]...)
	if path == "" {
		cmd.Err = fmt.Errorf("%s: %w", args[0], exec.ErrNotFound)
	}

	cmd.Args[0] = args[0]
	cmd.Env = p.env
	cmd.Dir = p.dir
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Credential = p.cred

	return cmd
}

func (s *supervisor) start(cmd *exec.Cmd) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	start := cmd.Start
	if w := s.work; w != nil && w.enter != nil {
		start = func() error { return w.enter(w.process, cmd) }
	}

	if err := start(); err != nil {
		return fmt.Errorf("start command: %w", err)
	}

	if s.children == nil {
		s.children = make(map[int]bool)
	}

	s.children[cmd.Process.Pid] = true

	return nil
}

func (s *supervisor) wait(cmd *exec.Cmd) error {
	err := cmd.Wait()

	s.mu.Lock()
	delete(s.children, cmd.Process.Pid)
	s.mu.Unlock()

	if err != nil {
		return fmt.Errorf("wait for command: %w", err)
	}

	return nil
}

// The control loop serializes launch and stop, but exec runs concurrently.
func (s *supervisor) launch(req proto.Request, logger *log.Logger) error {
	s.mu.Lock()

	active := s.work != nil
	if !active {
		s.defaults = profile{dir: "/", env: nil, cred: nil}
	}

	s.mu.Unlock()

	if active {
		return errors.New("workload already running")
	}

	p, err := settings(req)
	if err != nil {
		return err
	}

	sig, err := stopSignal(req.StopSignal)
	if err != nil {
		return err
	}

	if len(req.Args) == 0 {
		s.mu.Lock()
		s.defaults = p
		s.mu.Unlock()

		return nil
	}

	cmd := p.command(context.Background(), req.Args)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	w := &workload{process: nil, signal: sig, done: make(chan struct{}), enter: nil}
	if err := s.startWorkload(cmd, w, req.StopSignal); err != nil {
		return err
	}

	w.process = cmd.Process

	s.mu.Lock()
	s.work = w
	s.defaults = p
	s.mu.Unlock()

	go func() {
		err := s.wait(cmd)

		s.mu.Lock()
		s.work = nil
		s.defaults = profile{dir: "/", env: nil, cred: nil}

		close(w.done)
		s.mu.Unlock()

		logger.Printf("workload exited: %v", err)
	}()

	return nil
}

func (s *supervisor) stop(grace time.Duration, logger *log.Logger) {
	s.mu.Lock()
	w := s.work
	s.mu.Unlock()

	if w == nil {
		return
	}

	if err := w.process.Signal(w.signal); err != nil && !errors.Is(err, os.ErrProcessDone) {
		logger.Printf("signal workload: %v", err)
	}

	select {
	case <-w.done:
		return
	case <-time.After(grace):
		logger.Print("workload stop timed out")
	}

	if err := w.process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		logger.Printf("kill workload: %v", err)
	}
}
