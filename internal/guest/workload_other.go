//go:build !linux

package guest

import "os/exec"

func (s *supervisor) startWorkload(cmd *exec.Cmd, _ *workload, _ string) error {
	return s.start(cmd)
}
