package agent

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
)

type ptyProcess struct {
	master    *os.File
	command   *exec.Cmd
	cancel    context.CancelFunc
	closeOnce sync.Once
}

func startPTY(parent context.Context, shell, scope string, size guestapi.ShellResize) (*ptyProcess, error) {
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
		master:    master,
		command:   nil,
		cancel:    cancel,
		closeOnce: sync.Once{},
	}

	if err := process.resize(size); err != nil {
		_ = slave.Close()

		process.close()

		return nil, err
	}

	executable, args := shell, []string{"-l"}
	if scope != "" {
		executable = "/usr/bin/systemd-run"
		args = []string{
			"--scope",
			"--quiet",
			"--collect",
			"--slice=sbxrshell.slice",
			"--unit=" + scope,
			"--",
			shell,
			"-l",
		}
	}

	command := exec.CommandContext(ctx, executable, args...)
	command.Stdin = slave
	command.Stdout = slave
	command.Stderr = slave
	command.Env = []string{
		"HOME=/root",
		"LOGNAME=root",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"SHELL=" + shell,
		"TERM=xterm-256color",
		"USER=root",
	}
	//nolint:exhaustruct_v5 // The zero-valued process attributes are intentional.
	command.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}

	if err := command.Start(); err != nil {
		_ = slave.Close()

		process.close()

		return nil, fmt.Errorf("start login shell: %w", err)
	}

	process.command = command

	if err := slave.Close(); err != nil {
		process.close()

		_ = command.Wait()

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
		_ = p.command.Wait()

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
		if p.command != nil && p.command.Process != nil {
			_ = p.command.Process.Kill()
		}
	})
}
