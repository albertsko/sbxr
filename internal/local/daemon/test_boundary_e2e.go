//go:build sbxr_e2e

package daemon

import (
	"os"
	"path/filepath"
	"syscall"
)

// stage5TestBoundary stops only the tagged test daemon at an explicitly armed transition.
func stage5TestBoundary(dir, name string) {
	switch name {
	case "stop_persisted", "stop_requested", "wake_spawned":
	default:
		return
	}

	armed := filepath.Join(dir, ".stage5-arm-"+name)

	info, err := os.Lstat(armed)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() != 0 {
		return
	}

	if err := os.Rename(armed, filepath.Join(dir, ".stage5-reached-"+name)); err != nil {
		return
	}

	_ = syscall.Kill(os.Getpid(), syscall.SIGSTOP)
}
