//go:build darwin

package state

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func inspectProcess(pid int) (uint64, string, string, error) {
	if pid <= 0 {
		return 0, "", "", fmt.Errorf("process PID must be positive, got %d", pid)
	}

	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, "", "", fmt.Errorf("read process start time: %w", err)
	}

	if int(info.Proc.P_pid) != pid {
		return 0, "", "", fmt.Errorf("read process start time: PID %d does not exist", pid)
	}

	seconds := info.Proc.P_starttime.Sec
	microseconds := info.Proc.P_starttime.Usec

	if seconds < 0 || microseconds < 0 || microseconds >= 1_000_000 {
		return 0, "", "", fmt.Errorf("read process start time: invalid value %d.%06d", seconds, microseconds)
	}

	startTime := uint64(seconds)*1_000_000 + uint64(microseconds)
	if startTime == 0 {
		return 0, "", "", fmt.Errorf("read process start time: value is zero")
	}

	executable, err := darwinExecutable(pid)
	if err != nil {
		return 0, "", "", err
	}

	bootTime, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return 0, "", "", fmt.Errorf("read host boot session: %w", err)
	}

	bootSession := fmt.Sprintf("%d.%06d", bootTime.Sec, bootTime.Usec)

	return startTime, executable, bootSession, nil
}

func darwinExecutable(pid int) (string, error) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", fmt.Errorf("read process executable: %w", err)
	}

	if len(raw) < 5 {
		return "", fmt.Errorf("read process executable: malformed kern.procargs2 value")
	}

	argc := int(binary.NativeEndian.Uint32(raw[:4]))
	if argc <= 0 {
		return "", fmt.Errorf("read process executable: invalid argument count %d", argc)
	}

	end := bytes.IndexByte(raw[4:], 0)
	if end <= 0 {
		return "", fmt.Errorf("read process executable: missing executable path")
	}

	executable := string(raw[4 : 4+end])
	if !filepath.IsAbs(executable) {
		return "", fmt.Errorf("read process executable: path is not absolute: %q", executable)
	}

	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return "", fmt.Errorf("resolve process executable: %w", err)
	}

	return resolved, nil
}
