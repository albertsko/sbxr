package vmrun

import "syscall"

func childAttributes() *syscall.SysProcAttr {
	//nolint:exhaustruct_v5 // Only parent-death behavior differs from process defaults.
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
