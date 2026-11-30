//go:build sbxr_e2e

package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

func reclaimTrace(dir string) *os.File {
	file, err := os.OpenFile(filepath.Join(dir, ".stage6-reclaim"), os.O_WRONLY|os.O_APPEND|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		_ = file.Close()
		return nil
	}

	return file
}

// stage5TestBoundary marks an explicitly armed transition and stops the daemon at crash boundaries.
func stage5TestBoundary(dir, name string) {
	switch name {
	case "stop_persisted", "stop_requested", "wake_spawned", "resume_check":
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

	if name != "resume_check" {
		_ = syscall.Kill(os.Getpid(), syscall.SIGSTOP)
	}
}

// stage5TestSpawn records actual process starts only when a test owns an armed ledger.
func stage5TestSpawn(dir string, pid int) {
	path := filepath.Join(dir, ".stage5-spawns")

	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return
	}

	_, _ = file.WriteString(strconv.Itoa(pid) + "\n")
}
