package workload

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestChildOwnerPreservesExit(t *testing.T) {
	t.Parallel()
	// Only wait on registered children in this test, leaving the test runner alone.
	children := NewChildren(t.Context(), false)

	_, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", "exit 42"},
		[]*os.File{os.Stdin, os.Stdout, os.Stderr},
	)
	if err != nil {
		t.Fatalf("start real child: %v", err)
	}

	result := <-done
	if result.Code != 42 || result.Signal != "" {
		t.Fatalf("exit = %#v", result)
	}
}

func TestChildOwnerRecordsSignalAndExit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, command, signal string
		code                  int
	}{
		{name: "immediate_exit", command: "exit 42", code: 42},
		{name: "signal", command: "kill -TERM $$", signal: "SIGTERM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			children := NewChildren(t.Context(), false)

			_, done, err := children.Start(
				"/bin/sh",
				[]string{"sh", "-c", tc.command},
				[]*os.File{os.Stdin, os.Stdout, os.Stderr},
			)
			if err != nil {
				t.Fatal(err)
			}

			supervisor := New(t.TempDir(), children)
			supervisor.recordExit(done)

			got := supervisor.Status()
			if got.Workload != "exited" || got.Signal != tc.signal {
				t.Fatalf("status = %#v", got)
			}

			if tc.signal != "" {
				if got.ExitCode != nil {
					t.Fatal("signal reported as exit code")
				}

				return
			}

			if got.ExitCode == nil || *got.ExitCode != tc.code {
				t.Fatalf("exit code = %v", got.ExitCode)
			}

			*got.ExitCode = 99
			if *supervisor.Status().ExitCode != 42 {
				t.Fatal("caller mutated stored exit code")
			}
		})
	}
}

func TestChildOwnerSignalsOnlyRegisteredChildren(t *testing.T) {
	t.Parallel()

	children := NewChildren(t.Context(), false)
	if err := children.Kill(os.Getpid(), unix.SIGTERM); err != nil {
		t.Fatal(err)
	}

	pid, done, err := children.Start(
		"/bin/sh",
		[]string{"sh", "-c", "exec sleep 30"},
		[]*os.File{os.Stdin, os.Stdout, os.Stderr},
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := children.Kill(pid, unix.SIGTERM); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-done:
		if got.Signal != "SIGTERM" {
			t.Fatalf("signal = %#v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("registered child did not receive signal")
	}
}
