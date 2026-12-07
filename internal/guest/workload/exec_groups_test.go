package workload

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSweepSkipsGroupsOfInFlightExecs(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	owners := &execOwners{mu: sync.Mutex{}, ids: make(map[string]struct{})}

	sweeps := make(chan chan error)
	sweeper := make(chan struct{})

	go func() {
		defer close(sweeper)

		for reply := range sweeps {
			reply <- sweepExecGroups(t.Context(), false, owners.owned, root)
		}
	}()

	var execs sync.WaitGroup
	for i := range 16 {
		execs.Go(func() {
			name := fmt.Sprintf("exec-%d", i)
			group := filepath.Join(root, name)

			release := owners.claim(name)
			defer release()

			if err := os.Mkdir(group, 0o700); err != nil {
				t.Error(err)
				return
			}
			// A concurrent exec sweeps after this mkdir and before the process joins the group.
			reply := make(chan error)
			sweeps <- reply

			if err := <-reply; err != nil {
				t.Error(err)
			}

			if err := os.WriteFile(filepath.Join(group, "cgroup.events"), []byte("populated 1\n"), 0o600); err != nil {
				t.Errorf("sweep removed the group of an in-flight exec: %v", err)
			}
		})
	}

	execs.Wait()
	close(sweeps)
	<-sweeper

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 16 {
		t.Fatalf("groups after sweeps: %d", len(entries))
	}
}

func TestSweepRemovesReleasedEmptyGroups(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	owners := &execOwners{mu: sync.Mutex{}, ids: make(map[string]struct{})}
	release := owners.claim("exec-released")

	group := filepath.Join(root, "exec-released")
	if err := os.Mkdir(group, 0o700); err != nil {
		t.Fatal(err)
	}

	release()

	if err := sweepExecGroups(t.Context(), false, owners.owned, root); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(group); !os.IsNotExist(err) {
		t.Fatalf("released empty group remains: %v", err)
	}
}

func TestSweepGroupWrappedErrors(t *testing.T) {
	t.Parallel()

	for _, cause := range []error{unix.ENODEV, unix.EIO} {
		t.Run(cause.Error(), func(t *testing.T) {
			t.Parallel()

			failure := &os.PathError{Op: "read", Path: "cgroup.events", Err: cause}

			err := sweepExecGroup(t.Context(), false, "exec-test", func(string) error { return failure })
			if errors.Is(cause, unix.ENODEV) && err != nil {
				t.Fatalf("removed cgroup: %v", err)
			}

			if errors.Is(cause, unix.EIO) && !errors.Is(err, unix.EIO) {
				t.Fatalf("lost IO failure: %v", err)
			}
		})
	}
}
