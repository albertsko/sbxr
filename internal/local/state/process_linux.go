//go:build linux

package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func inspectProcess(pid int) (uint64, string, string, error) {
	if pid <= 0 {
		return 0, "", "", fmt.Errorf("process PID must be positive, got %d", pid)
	}

	procDir := filepath.Join(string(filepath.Separator), "proc", strconv.Itoa(pid))

	stat, err := readLinuxProcessStat(procDir)
	if err != nil {
		return 0, "", "", fmt.Errorf("read process start time: %w", err)
	}

	startTime, err := parseLinuxStartTime(string(stat))
	if err != nil {
		return 0, "", "", err
	}

	executable, err := os.Readlink(filepath.Join(procDir, "exe"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// The process may have exited since the first stat read.
			if _, statErr := readLinuxProcessStat(procDir); errors.Is(statErr, syscall.ESRCH) {
				return 0, "", "", fmt.Errorf("read process executable: %w", statErr)
			}
		}

		return 0, "", "", fmt.Errorf("read process executable: %w", err)
	}

	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return 0, "", "", fmt.Errorf("resolve process executable: %w", err)
	}

	bootSessionBytes, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return 0, "", "", fmt.Errorf("read host boot session: %w", err)
	}

	bootSession := strings.TrimSpace(string(bootSessionBytes))
	if bootSession == "" {
		return 0, "", "", fmt.Errorf("host boot session is empty")
	}

	return startTime, executable, bootSession, nil
}

func readLinuxProcessStat(procDir string) ([]byte, error) {
	stat, err := os.ReadFile(filepath.Join(procDir, "stat"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, syscall.ESRCH
	}

	if err != nil {
		return nil, fmt.Errorf("read process stat: %w", err)
	}

	// Zombies retain their PID but have exited and no longer have an executable.
	closingName := strings.LastIndex(string(stat), ") ")
	if closingName >= 0 && strings.HasPrefix(string(stat[closingName+2:]), "Z ") {
		return nil, syscall.ESRCH
	}

	return stat, nil
}

func parseLinuxStartTime(stat string) (uint64, error) {
	const startTimeIndexAfterCommand = 19

	closingName := strings.LastIndexByte(stat, ')')
	if closingName < 0 || closingName+2 >= len(stat) {
		return 0, fmt.Errorf("parse process stat: missing command name")
	}

	fields := strings.Fields(stat[closingName+2:])

	if len(fields) <= startTimeIndexAfterCommand {
		return 0, fmt.Errorf(
			"parse process stat: got %d fields after command, want at least %d",
			len(fields),
			startTimeIndexAfterCommand+1,
		)
	}

	startTime, err := strconv.ParseUint(fields[startTimeIndexAfterCommand], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse process start time: %w", err)
	}

	if startTime == 0 {
		return 0, fmt.Errorf("parse process start time: value is zero")
	}

	return startTime, nil
}
