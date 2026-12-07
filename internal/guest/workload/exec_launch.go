package workload

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// execLaunch owns a detached command until its execution is registered.
type execLaunch struct {
	pidPath  string
	children *Children
	group    string
	console  *os.File
	cleanup  func()
}

func (launch *execLaunch) finish(
	pidPath string,
	track func(int, *os.File, func()) (*Execution, error),
) (*Execution, error) {
	launch.pidPath = pidPath

	data, err := os.ReadFile(pidPath)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("read exec PID: %w", err), launch.abort())
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return nil, errors.Join(errors.New("invalid exec PID"), launch.abort())
	}

	execution, err := track(pid, launch.console, launch.cleanup)
	if err != nil {
		err = errors.Join(err, launch.abort())
	}

	return execution, err
}

func (launch *execLaunch) abort() error {
	defer launch.cleanup()

	if launch.console != nil {
		_ = launch.console.Close()
	}

	if err := killExecGroup(launch.group); err != nil {
		return err
	}
	// Only the detached direct child belongs to this wait owner. Other descendants may have their own parents.
	data, err := os.ReadFile(launch.pidPath)
	if err != nil {
		return nil
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return nil
	}

	done := launch.children.Watch(pid)

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()

	select {
	case <-done:
		return nil
	case <-timer.C:
		return errors.New("timed out reaping failed exec child")
	}
}
