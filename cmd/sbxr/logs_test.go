package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	written, _ := b.data.Write(data) // A bytes.Buffer write never fails.

	return written, nil
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.data.String()
}

// followConsole runs copyConsole with -f in the current synctest bubble and returns its stop function.
func followConsole(t *testing.T, output io.Writer, path string) func() error {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- copyConsole(ctx, output, path, true) }()

	synctest.Wait()

	return func() error {
		cancel()
		synctest.Wait()

		select {
		case err := <-done:
			return err
		default:
			t.Fatal("follow did not stop at cancellation")

			return nil
		}
	}
}

func writeConsole(t *testing.T, path, data string, flag int) {
	t.Helper()

	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|flag, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	defer file.Close()

	if _, err := file.WriteString(data); err != nil {
		t.Fatal(err)
	}
}

func openDescriptors(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}

	return len(entries)
}

//nolint:paralleltest // The descriptor count covers the whole process.
func TestConsoleFollowRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.log")
	descriptors := openDescriptors(t)

	synctest.Test(t, func(t *testing.T) {
		var output lockedBuffer

		writeConsole(t, path, "old\n", os.O_TRUNC)
		stop := followConsole(t, &output, path)

		if got := output.String(); got != "old\n" {
			t.Fatalf("initial output = %q", got)
		}

		writeConsole(t, path, "new\n", os.O_TRUNC) // The VM host truncates in place at each start.
		time.Sleep(consoleTick)
		synctest.Wait()

		if got := output.String(); got != "old\nnew\n" {
			t.Fatalf("after same-size restart = %q", got)
		}

		writeConsole(t, path, "newer output\n", os.O_TRUNC)
		time.Sleep(consoleTick)
		synctest.Wait()

		if got := output.String(); got != "old\nnew\nnewer output\n" {
			t.Fatalf("after longer restart = %q", got)
		}

		writeConsole(t, path+".next", "next\n", os.O_TRUNC)
		writeConsole(t, path, "tail\n", os.O_APPEND)

		if err := os.Rename(path+".next", path); err != nil {
			t.Fatal(err)
		}

		time.Sleep(consoleTick)
		synctest.Wait()

		if got := output.String(); got != "old\nnew\nnewer output\ntail\nnext\n" {
			t.Fatalf("after replacement = %q", got)
		}

		if err := stop(); err != nil {
			t.Fatal(err)
		}
	})

	if got := openDescriptors(t); got != descriptors {
		t.Fatalf("open descriptors = %d, want %d", got, descriptors)
	}
}

func TestConsoleFollowWaitsForFirstBoot(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "console.log")

	synctest.Test(t, func(t *testing.T) {
		var output lockedBuffer

		stop := followConsole(t, &output, path)

		time.Sleep(3 * consoleTick)
		synctest.Wait()

		writeConsole(t, path, "boot\n", os.O_TRUNC)
		time.Sleep(consoleTick)
		synctest.Wait()

		if got := output.String(); got != "boot\n" {
			t.Fatalf("output = %q", got)
		}

		if err := stop(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestConsoleCopy(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.log")

	var output bytes.Buffer
	if err := copyConsole(t.Context(), &output, missing, false); err != nil || output.Len() != 0 {
		t.Fatalf("before first boot: %q %v", output.String(), err)
	}

	binary := filepath.Join(dir, "binary.log")

	want := append(bytes.Repeat([]byte("x"), 200<<10), 0, 0xff, '\r', '\n', 0x1b)

	if err := os.WriteFile(binary, want, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := copyConsole(t.Context(), &output, binary, false); err != nil || !bytes.Equal(output.Bytes(), want) {
		t.Fatalf("binary copy: %d bytes, %v", output.Len(), err)
	}

	failure := errors.New("output closed")
	if err := copyConsole(t.Context(), failingWriter{failure}, binary, false); !errors.Is(err, failure) {
		t.Fatalf("output failure = %v", err)
	}

	link := filepath.Join(dir, "link.log")
	if err := os.Symlink(binary, link); err != nil {
		t.Fatal(err)
	}

	fifo := filepath.Join(dir, "fifo.log")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{link, fifo, dir} {
		for _, follow := range []bool{false, true} {
			err := copyConsole(t.Context(), io.Discard, path, follow)
			if err == nil || !strings.Contains(err.Error(), "regular file") {
				t.Errorf("%s follow=%t: error = %v", filepath.Base(path), follow, err)
			}
		}
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

//nolint:paralleltest // daemonTestStore isolates process environment.
func TestLogsCommand(t *testing.T) {
	store := daemonTestStore(t)
	createTestVM(t, store)

	var output bytes.Buffer
	if err := run([]string{"vm", logsCommandName, daemonTestVM}, &output, io.Discard); err != nil || output.Len() != 0 {
		t.Fatalf("before first boot: %q %v", output.String(), err)
	}

	writeConsole(t, filepath.Join(store.State, "vms", daemonTestVM, "console.log"), "kernel\nworkload\n", os.O_TRUNC)

	lock, err := store.Lock(daemonTestVM)
	if err != nil {
		t.Fatal(err)
	}

	defer lock.Close()

	if err := run([]string{"vm", logsCommandName, daemonTestVM}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}

	if got := output.String(); got != "kernel\nworkload\n" {
		t.Fatalf("running VM logs = %q", got)
	}

	for _, name := range []string{credentialMissingVM, "../escape"} {
		if err := run([]string{"vm", logsCommandName, name, "-f"}, io.Discard, io.Discard); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
