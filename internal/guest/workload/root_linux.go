package workload

import (
	"errors"
	"fmt"
	"os"
)

// OpenRoot pins the live workload mount view while excluding child reaping and PID reuse.
func (s *Supervisor) OpenRoot() (*os.File, error) {
	s.mu.Lock()
	pid := s.childPID
	s.mu.Unlock()

	if pid <= 1 || s.children == nil {
		return nil, errors.New("workload unavailable")
	}

	s.children.mu.Lock()
	defer s.children.mu.Unlock()

	if s.children.waiting[pid] == nil {
		return nil, errors.New("workload unavailable")
	}

	root, err := os.Open(fmt.Sprintf("/proc/%d/root", pid))
	if err != nil {
		return nil, fmt.Errorf("open live workload root: %w", err)
	}

	return root, nil
}
