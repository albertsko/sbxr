package workload

import (
	"context"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// Execution owns one command's exit notification, process group and resources.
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

	for _, execution := range active {
		select {
		case <-execution.Exited:
		case <-ctx.Done():
			return fmt.Errorf("wait for exec groups: %w", ctx.Err())
		}
	}

	return nil
}
