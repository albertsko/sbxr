package workload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestFailedExecRegistrationReapsLaunch(t *testing.T) {
	t.Parallel()

	for _, failure := range []string{"missing-pid", "invalid-pid", "process-handle"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			children := NewChildren(ctx, false)

			process, err := os.StartProcess(
				"/bin/sleep",
				[]string{"sleep", "30"},
				&os.ProcAttr{Files: []*os.File{os.Stdin, os.Stdout, os.Stderr}},
			)
			if err != nil {
				t.Fatal(err)
			}

			pid := process.Pid
			_ = process.Release()

			reaped := false
			defer func() {
				if !reaped {
					done := children.Watch(pid)
					_ = children.Kill(pid, unix.SIGKILL)

					<-done
				}
			}()

			dir := t.TempDir()
			if err := os.WriteFile(
				filepath.Join(dir, "cgroup.procs"),
				fmt.Appendf(nil, "%d\n", pid),
				0o600,
			); err != nil {
				t.Fatal(err)
			}

			console, err := os.CreateTemp(t.TempDir(), "console")
			if err != nil {
				t.Fatal(err)
			}
			defer console.Close()

			launch := &execLaunch{children: children, group: dir, console: console, cleanup: func() {}}
			pidPath := filepath.Join(dir, "pid")

			if failure != "missing-pid" {
				data := "broken"
				if failure == "process-handle" {
					data = fmt.Sprint(pid)
				}

				if err := os.WriteFile(pidPath, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			_, err = launch.finish(
				pidPath,
				func(int, *os.File, func()) (*Execution, error) { return nil, errors.New("process handle failure") },
			)
			if err == nil {
				t.Fatal("registration unexpectedly succeeded")
			}

			if _, err := console.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("console remains open: %v", err)
			}

			deadline := time.Now().Add(time.Second)
			for unix.Kill(pid, 0) == nil && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}

			if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
				t.Fatalf("launched command survived registration failure: %v", err)
			}

			reaped = true
		})
	}
}
