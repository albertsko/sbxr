package workload

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/proto"

	"golang.org/x/sys/unix"
)

// ChildExit is the exit disposition collected by the sole wait owner.
type ChildExit struct {
	Code   int
	Signal string
}

// Children owns every wait in normal PID 1 mode. Do not mix it with exec.Cmd.Wait.
type Children struct {
	mu      sync.Mutex
	waiting map[int]chan ChildExit
	pending map[int]ChildExit
}

// NewChildren starts the single child-wait owner.
func NewChildren(ctx context.Context, adopt bool) *Children {
	return newChildren(ctx, adopt, time.Minute)
}

func newChildren(ctx context.Context, adopt bool, safetyInterval time.Duration) *Children {
	c := &Children{mu: sync.Mutex{}, waiting: make(map[int]chan ChildExit), pending: nil}
	exits := make(chan os.Signal, 1)

	signal.Notify(exits, unix.SIGCHLD)
	go c.reap(ctx, adopt, safetyInterval, exits)

	return c
}

// Start launches a child whose wait belongs to this owner.
func (c *Children) Start(path string, args []string, files []*os.File) (int, <-chan ChildExit, error) {
	return c.StartProcess(path, args, &os.ProcAttr{Dir: "", Env: os.Environ(), Files: files, Sys: nil})
}

// StartProcess launches a helper with explicit terminal and environment settings.
func (c *Children) StartProcess(path string, args []string, attributes *os.ProcAttr) (int, <-chan ChildExit, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	process, err := os.StartProcess(path, args, attributes)
	if err != nil {
		return 0, nil, fmt.Errorf("start child: %w", err)
	}

	done := make(chan ChildExit, 1)
	c.waiting[process.Pid] = done
	pid := process.Pid
	_ = process.Release() // The wait owner collects the process through wait4.

	return pid, done, nil
}

// Watch registers a container PID before crun starts its process.
func (c *Children) Watch(pid int) <-chan ChildExit {
	c.mu.Lock()
	defer c.mu.Unlock()

	done := make(chan ChildExit, 1)
	if result, ok := c.pending[pid]; ok {
		done <- result

		close(done)
		delete(c.pending, pid)

		return done
	}

	c.waiting[pid] = done
	c.wait(pid) // A launch may have consumed SIGCHLD before registration.

	return done
}

func (c *Children) reap(ctx context.Context, adopt bool, safetyInterval time.Duration, exits chan os.Signal) {
	defer signal.Stop(exits)

	ticker := time.NewTicker(safetyInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-exits:
		}

		c.mu.Lock()
		// During launch, reap registered helpers only. Unknown adopted children wait for Watch.
		if adopt && c.pending == nil {
			for c.wait(-1) {
			}
		} else {
			for pid := range c.waiting {
				c.wait(pid)
			}
		}
		c.mu.Unlock()
	}
}

func (c *Children) wait(pid int) bool {
	var status unix.WaitStatus

	found, err := unix.Wait4(pid, &status, unix.WNOHANG, nil)
	if err != nil || found <= 0 {
		return false
	}

	result := ChildExit{Code: status.ExitStatus(), Signal: ""}
	if status.Signaled() {
		result.Code = 128 + int(status.Signal())

		result.Signal = unix.SignalName(status.Signal())
		if result.Signal == "" {
			result.Signal = fmt.Sprintf("signal %d", status.Signal())
		}
	}

	if done := c.waiting[found]; done != nil {
		done <- result

		close(done)
		delete(c.waiting, found)
	} else if c.pending != nil {
		c.pending[found] = result
	}

	return true
}

// Kill signals a registered child while excluding concurrent reaping and PID reuse.
func (c *Children) Kill(pid int, signal unix.Signal) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.waiting[pid] == nil {
		return nil
	}

	if err := unix.Kill(pid, signal); err != nil {
		return fmt.Errorf("signal child: %w", err)
	}

	return nil
}

// KillRegistered signals only the child associated with this wait registration.
func (c *Children) KillRegistered(pid int, registration <-chan ChildExit, signal unix.Signal) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if registration == nil || c.waiting[pid] != registration {
		return nil
	}

	if err := unix.Kill(pid, signal); err != nil {
		return fmt.Errorf("signal registered child: %w", err)
	}

	return nil
}

const containerID = "workload"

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
