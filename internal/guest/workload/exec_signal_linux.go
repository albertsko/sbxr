package workload

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func signalExecGroup(leaderFD, groupID int, group string, signal unix.Signal) error {
	err := unix.PidfdSendSignal(leaderFD, signal, nil, unix.PIDFD_SIGNAL_PROCESS_GROUP)
	if err == nil {
		return nil
	}

	if !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("signal exec group: %w", err)
	}
	// The leader may already be reaped while a child still holds the process group.
	data, err := os.ReadFile(filepath.Join(group, "cgroup.procs"))
	if err != nil {
		return fmt.Errorf("read exec group: %w", err)
	}

	for field := range strings.FieldsSeq(string(data)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			return fmt.Errorf("parse exec group member: %w", err)
		}

		sent, err := signalExecMember(pid, groupID, signal)
		if err != nil || sent {
			return err
		}
	}

	return nil
}

func signalExecMember(pid, groupID int, signal unix.Signal) (bool, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("open exec group member: %w", err)
	}

	defer func() { _ = unix.Close(fd) }()

	current, err := unix.Getpgid(pid)
	if errors.Is(err, unix.ESRCH) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("read exec process group: %w", err)
	}

	if current != groupID {
		return false, nil
	} // Preserve children that deliberately left the group.

	err = unix.PidfdSendSignal(fd, signal, nil, unix.PIDFD_SIGNAL_PROCESS_GROUP)
	if errors.Is(err, unix.ESRCH) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("signal exec group member: %w", err)
	}

	return true, nil
}
