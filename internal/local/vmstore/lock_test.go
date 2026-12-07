package vmstore_test

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmstore"
)

func TestLockWaitsForDuplicate(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		hold time.Duration
		busy bool
	}{
		{name: "brief", hold: 50 * time.Millisecond, busy: false},
		{name: "long", hold: time.Second, busy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := newStore(t)
			lock, err := store.Lock("alpha")
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()

			fd, err := syscall.Dup(int(lock.Fd()))
			if err != nil {
				t.Fatal(err)
			}

			syscall.CloseOnExec(fd)

			duplicate := os.NewFile(uintptr(fd), lock.Name())
			if err := lock.Close(); err != nil {
				duplicate.Close()
				t.Fatal(err)
			}

			released := make(chan struct{})

			go func() {
				time.Sleep(tc.hold)
				duplicate.Close()
				close(released)
			}()

			defer func() { <-released }()

			started := time.Now()
			acquired, err := store.Lock("alpha")
			elapsed := time.Since(started)

			if acquired != nil {
				acquired.Close()
			}

			if tc.busy {
				if !errors.Is(err, vmstore.ErrBusy) {
					t.Fatalf("Lock = %v, want ErrBusy while duplicate remains held", err)
				}

				if elapsed < 200*time.Millisecond || elapsed > 750*time.Millisecond {
					t.Fatalf("Lock waited %s, want bounded retry near 250ms", elapsed)
				}
			} else if err != nil {
				t.Fatalf("Lock after brief duplicate = %v, want success", err)
			}
		})
	}
}
