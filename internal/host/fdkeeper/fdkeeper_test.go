//go:build darwin || linux

package fdkeeper

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const helperEnvironment = "SBXR_FDKEEPER_HELPER"

func TestOwnerReplacementAfterSIGKILL(t *testing.T) {
	t.Parallel()

	socketPair, err := testSocketPair()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = unix.Close(socketPair[0])
	})

	socketPath := filepath.Join(shortTempDir(t), "keeper.sock")
	server := startHelper(t, "server", socketPath, "", socketPair[1])
	waitForLine(t, server.scanner, "ready")

	info, err := os.Stat(socketPath)
	if err != nil {
		t.Fatal(err)
	}

	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("control socket mode = %04o, want 0700", got)
	}

	first := startHelper(t, "owner", socketPath, "first", -1)
	waitForLine(t, first.scanner, "ready")
	readDatagram(t, socketPair[0], "first")

	first.stop(t, true)

	second := startHelper(t, "owner", socketPath, "second", -1)
	waitForLine(t, second.scanner, "ready")
	readDatagram(t, socketPair[0], "second")
	second.stop(t, true)

	server.stop(t, false)
}

func TestOneLiveOwnerAtATime(t *testing.T) {
	t.Parallel()

	socketPair, err := testSocketPair()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = unix.Close(socketPair[0])
	})

	socketPath := filepath.Join(shortTempDir(t), "keeper.sock")

	server, err := Listen(Config{
		SocketPath: socketPath,
		FD:         socketPair[1],
		OwnerUID:   uint32(os.Getuid()),
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)
	go func() {
		done <- server.Serve(ctx)
	}()

	t.Cleanup(func() {
		cancel()

		if err := <-done; err != nil {
			t.Errorf("Serve() error = %v", err)
		}
	})

	first, err := Acquire(t.Context(), socketPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = first.Close()
	})

	flags, err := unix.FcntlInt(first.File().Fd(), unix.F_GETFD, 0)
	if err != nil {
		t.Fatal(err)
	}

	if flags&unix.FD_CLOEXEC == 0 {
		t.Error("transferred descriptor does not have FD_CLOEXEC")
	}

	if _, err := Acquire(t.Context(), socketPath); !errors.Is(err, ErrOwnerActive) {
		t.Fatalf("second Acquire() error = %v, want %v", err, ErrOwnerActive)
	}
}

func TestListenMakesOwnedDirectoryPrivate(t *testing.T) {
	t.Parallel()

	socketPair, err := testSocketPair()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = unix.Close(socketPair[0])
	})

	dir := shortTempDir(t)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	server, err := Listen(Config{
		SocketPath: filepath.Join(dir, "keeper.sock"),
		FD:         socketPair[1],
		OwnerUID:   uint32(os.Getuid()),
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = server.Close()
	})

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}

	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("socket directory mode = %04o, want 0700", got)
	}
}

func TestFDKeeperHelperProcess(t *testing.T) {
	t.Parallel()

	mode := os.Getenv(helperEnvironment)
	if mode == "" {
		return
	}

	socketPath := os.Getenv("SBXR_FDKEEPER_SOCKET")

	switch mode {
	case "server":
		server, err := Listen(Config{
			SocketPath: socketPath,
			FD:         3,
			OwnerUID:   uint32(os.Getuid()),
		})
		if err != nil {
			t.Fatal(err)
		}

		fmt.Println("ready")

		ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		if err := server.Serve(ctx); err != nil {
			t.Fatal(err)
		}
	case "owner":
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		lease := acquireEventually(ctx, t, socketPath)
		if _, err := lease.File().Write([]byte(os.Getenv("SBXR_FDKEEPER_MESSAGE"))); err != nil {
			t.Fatal(err)
		}

		fmt.Println("ready")

		stopped := make(chan os.Signal, 1)

		signal.Notify(stopped, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(stopped)

		<-stopped

		if err := lease.Close(); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown helper mode %q", mode)
	}
}

func acquireEventually(ctx context.Context, t *testing.T, socketPath string) *Lease {
	t.Helper()

	for {
		lease, err := Acquire(ctx, socketPath)
		if err == nil {
			return lease
		}

		if !errors.Is(err, ErrOwnerActive) {
			t.Fatal(err)
		}

		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			t.Fatal(ctx.Err())
		case <-timer.C:
		}
	}
}

type helperProcess struct {
	command *exec.Cmd
	scanner *bufio.Scanner
	once    sync.Once
	stderr  strings.Builder
}

func startHelper(t *testing.T, mode, socketPath, message string, fd int) *helperProcess {
	t.Helper()

	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFDKeeperHelperProcess$")

	command.Env = append(
		os.Environ(),
		helperEnvironment+"="+mode,
		"SBXR_FDKEEPER_SOCKET="+socketPath,
		"SBXR_FDKEEPER_MESSAGE="+message,
	)

	if fd >= 0 {
		file := os.NewFile(uintptr(fd), "network-descriptor")
		if file == nil {
			t.Fatalf("os.NewFile(%d) returned nil", fd)
		}

		command.ExtraFiles = []*os.File{file}
	}

	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	process := &helperProcess{
		command: command,
		scanner: bufio.NewScanner(stdout),
	}

	command.Stderr = &process.stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	if len(command.ExtraFiles) > 0 {
		_ = command.ExtraFiles[0].Close()
	}

	t.Cleanup(func() {
		process.stop(t, false)
	})

	return process
}

func (process *helperProcess) stop(t *testing.T, requireKill bool) {
	t.Helper()

	process.once.Do(func() {
		err := process.command.Process.Kill()
		if requireKill && err != nil {
			t.Errorf("kill helper: %v", err)
		}

		waitErr := process.command.Wait()

		if requireKill {
			if _, ok := errors.AsType[*exec.ExitError](waitErr); !ok {
				t.Errorf("wait for killed helper: %v", waitErr)
			}
		}

		if !requireKill && waitErr != nil {
			exitErr, ok := errors.AsType[*exec.ExitError](waitErr)
			if !ok || !exitErr.Success() {
				t.Logf("helper stopped with %v: %s", waitErr, process.stderr.String())
			}
		}
	})
}

func waitForLine(t *testing.T, scanner *bufio.Scanner, want string) {
	t.Helper()

	result := make(chan string, 1)

	go func() {
		if scanner.Scan() {
			result <- scanner.Text()
			return
		}

		result <- ""
	}()

	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()

	select {
	case got := <-result:
		if got != want {
			t.Fatalf("helper output = %q, want %q", got, want)
		}
	case <-timer.C:
		t.Fatalf("timed out waiting for helper output %q", want)
	}
}

func readDatagram(t *testing.T, fd int, want string) {
	t.Helper()

	timeout := unix.NsecToTimeval((10 * time.Second).Nanoseconds())
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &timeout); err != nil {
		t.Fatal(err)
	}

	buffer := make([]byte, len(want)+1)

	n, err := unix.Read(fd, buffer)
	if err != nil {
		t.Fatal(err)
	}

	if got := string(buffer[:n]); got != want {
		t.Errorf("received datagram = %q, want %q", got, want)
	}
}

func TestValidateConfigRejectsBadFD(t *testing.T) {
	t.Parallel()

	err := validateConfig(Config{
		SocketPath: filepath.Join(shortTempDir(t), "keeper.sock"),
		FD:         -1,
		OwnerUID:   uint32(os.Getuid()),
	})
	if err == nil || !strings.Contains(err.Error(), strconv.Itoa(-1)) {
		t.Fatalf("validateConfig() error = %v, want invalid FD", err)
	}
}

func testSocketPair() ([2]int, error) {
	socketPair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		return [2]int{}, fmt.Errorf("create test socket pair: %w", err)
	}

	unix.CloseOnExec(socketPair[0])
	unix.CloseOnExec(socketPair[1])

	return socketPair, nil
}

func shortTempDir(t *testing.T) string {
	t.Helper()

	//nolint:usetesting // t.TempDir paths exceed the 104-byte macOS unix socket limit.
	dir, err := os.MkdirTemp(
		"",
		"fdk-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove short temporary directory: %v", err)
		}
	})

	return dir
}
