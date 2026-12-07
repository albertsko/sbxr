package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "read" {
		data, err := os.ReadFile(os.Args[2])
		if err != nil {
			fmt.Print("pending")
			return
		}
		fmt.Print(string(data))
		return
	}
	if err := serve(); err != nil {
		panic(err)
	}
}

func serve() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	if err := os.MkdirAll("/var/run", 0o755); err != nil {
		return err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", "/var/run/docker.sock")
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.WriteFile("/listening", []byte("ready"), 0o600); err != nil {
		return err
	}
	for index := range 2 {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		if err := os.WriteFile(fmt.Sprintf("/accepted-%d", index), []byte("ready"), 0o600); err != nil {
			return err
		}
		if index == 0 {
			if _, err := io.ReadAll(conn); err != nil {
				return err
			}
			if _, err := io.WriteString(conn, "AFTER_EOF"); err != nil {
				return err
			}
		}
		// The second connection never reads, forcing backpressure through both relay hops.
		raw, err := conn.(*net.UnixConn).SyscallConn()
		if err != nil {
			return err
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			closed := false
			var pollErr error
			if err := raw.Control(func(fd uintptr) {
				fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
				_, err := unix.Poll(fds, 0)
				closed, pollErr = pollDisconnected(fds[0].Revents, err)
			}); err != nil {
				return err
			}
			if pollErr != nil {
				return pollErr
			}
			if closed {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("backend %d retained after client close", index)
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = conn.Close()
		if err := os.WriteFile(fmt.Sprintf("/disconnected-%d", index), []byte("closed"), 0o600); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return nil
}

func pollDisconnected(revents int16, err error) (bool, error) {
	if errors.Is(err, unix.EINTR) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("poll backend disconnect: %w", err)
	}
	return revents&(unix.POLLHUP|unix.POLLERR) != 0, nil
}
