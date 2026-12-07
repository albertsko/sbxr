package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall"

	"github.com/albertsko/sbxr/internal/guest/workload"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
)

type ptyProcess struct {
	master    *os.File
	children  *workload.Children
	pid       int
	done      <-chan workload.ChildExit
	cancel    context.CancelFunc
	closeOnce sync.Once
}

func startPTY(
	parent context.Context,
	children *workload.Children,
	shell string,
	size guestapi.ShellResize,
) (*ptyProcess, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, fmt.Errorf("open PTY master: %w", err)
	}

	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		_ = master.Close()

		return nil, fmt.Errorf("unlock PTY: %w", err)
	}

	number, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		_ = master.Close()

		return nil, fmt.Errorf("get PTY number: %w", err)
	}

	slave, err := os.OpenFile("/dev/pts/"+strconv.Itoa(number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()

		return nil, fmt.Errorf("open PTY slave: %w", err)
	}

	ctx, cancel := context.WithCancel(parent)
	process := &ptyProcess{
		master:   master,
		children: children, pid: 0, done: nil,
		cancel:    cancel,
		closeOnce: sync.Once{},
	}

	if err := process.resize(size); err != nil {
		_ = slave.Close()

		process.close()

		return nil, fmt.Errorf("start PTY: %w", err)
	}

	pid, done, err := children.StartProcess(shell, []string{shell, "-l"}, &os.ProcAttr{
		Dir: "",
		Env: []string{
			"HOME=/root",
			"LOGNAME=root",
			"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"SHELL=" + shell,
			"TERM=xterm-256color",
			"USER=root",
		},
		Files: []*os.File{slave, slave, slave},
		//nolint:exhaustruct_v5 // Only session and controlling-terminal attributes are needed.
		Sys: &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0},
	})
	if err != nil {
		_ = slave.Close()

		process.close()

		return nil, fmt.Errorf("start PTY: %w", err)
	}

	process.pid = pid
	process.done = done

	context.AfterFunc(ctx, func() { _ = children.Kill(pid, unix.SIGKILL) })

	if err := slave.Close(); err != nil {
		process.close()

		<-done

		return nil, fmt.Errorf("close parent PTY slave: %w", err)
	}

	return process, nil
}

func (p *ptyProcess) bridge(conn net.Conn) error {
	done := make(chan struct{}, 3)

	var workers sync.WaitGroup
	workers.Go(func() {
		// Closing either endpoint ends the other copy and the shell.
		_, _ = io.Copy(p.master, conn)

		done <- struct{}{}
	})
	workers.Go(func() {
		_, _ = io.Copy(conn, p.master)

		done <- struct{}{}
	})
	workers.Go(func() {
		<-p.done

		done <- struct{}{}
	})

	<-done
	p.close()

	_ = conn.Close()

	workers.Wait()

	return nil
}

func (p *ptyProcess) resize(size guestapi.ShellResize) error {
	window := &unix.Winsize{
		Row:    size.Rows,
		Col:    size.Columns,
		Xpixel: 0,
		Ypixel: 0,
	}
	if err := unix.IoctlSetWinsize(int(p.master.Fd()), unix.TIOCSWINSZ, window); err != nil {
		return fmt.Errorf("resize PTY: %w", err)
	}

	return nil
}

func (p *ptyProcess) close() {
	p.closeOnce.Do(func() {
		p.cancel()

		_ = p.master.Close()
		if p.pid != 0 {
			_ = p.children.Kill(p.pid, unix.SIGKILL)
		}
	})
}

// watchExecDisconnect observes hangup even while the input pump is blocked on a full pipe.
func watchExecDisconnect(parent context.Context, conn net.Conn, disconnect func()) func() {
	socket, ok := conn.(interface {
		SyscallConn() (syscall.RawConn, error)
	})
	if !ok {
		return func() {}
	}

	raw, err := socket.SyscallConn()
	if err != nil {
		disconnect()
		return func() {}
	}

	ctx, cancel := context.WithCancel(parent)

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)

		for ctx.Err() == nil {
			closed := false

			err := raw.Control(func(fd uintptr) {
				// #nosec G115 -- Linux file descriptors fit signed 32-bit integers.
				descriptors := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLRDHUP, Revents: 0}}
				_, pollErr := unix.Poll(descriptors, 100)
				closed = (pollErr != nil && !errors.Is(pollErr, unix.EINTR)) ||
					descriptors[0].Revents&(unix.POLLRDHUP|unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0
			})
			if err != nil || closed {
				disconnect()
				return
			}
		}
	}()

	return func() { cancel(); <-stopped }
}
