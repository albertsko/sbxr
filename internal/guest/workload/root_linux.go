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
	registration := s.childRegistration
	s.mu.Unlock()

	if pid <= 1 || s.children == nil {
		return nil, errors.New("workload unavailable")
	}

	return s.children.openRoot(pid, registration, fmt.Sprintf("/proc/%d/root", pid))
}
