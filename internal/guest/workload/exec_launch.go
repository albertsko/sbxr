package workload

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// execLaunch owns a detached command until its execution is registered.
type execLaunch struct {
	children *Children
	group    string
	console  *os.File
	cleanup  func()
}

func (launch *execLaunch) finish(
	pidPath string,
	track func(int, *os.File, func()) (*Execution, error),
) (*Execution, error) {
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

	data, err := os.ReadFile(filepath.Join(launch.group, "cgroup.procs"))
	if err != nil {
		return fmt.Errorf("read failed exec group: %w", err)
	}

	var waits []<-chan ChildExit

	for field := range strings.FieldsSeq(string(data)) {
		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 1 {
			return errors.New("invalid failed exec group PID")
		}

		waits = append(waits, launch.children.Watch(pid))
		_ = launch.children.Kill(pid, unix.SIGKILL)
	}
	// Also kill children forked after the membership snapshot.
	killErr := os.WriteFile(filepath.Join(launch.group, "cgroup.kill"), []byte("1"), 0o600)

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()

	for _, done := range waits {
		select {
		case <-done:
		case <-timer.C:
			return errors.Join(killErr, errors.New("timed out reaping failed exec"))
		}
	}

	if killErr != nil {
		return fmt.Errorf("kill failed exec group: %w", killErr)
	}

	return nil
}
