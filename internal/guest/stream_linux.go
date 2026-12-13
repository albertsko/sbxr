package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/proto"
)

const (
	ttyMode     = "tty"
	pipeMode    = "pipe"
	stdinFrame  = "stdin"
	stdoutFrame = "stdout"
	exitFrame   = "exit"
)

// Keep the handshake decoder from reading past the request into the first frame.
type sessionConn struct {
	io.ReadWriteCloser
	requestDone bool
	pending     []byte
}

func (c *sessionConn) Read(p []byte) (int, error) {
	if len(c.pending) > 0 {
		n := copy(p, c.pending)
		c.pending = c.pending[n:]

		return n, nil
	}

	n, err := c.ReadWriteCloser.Read(p)
	if !c.requestDone {
		if i := bytes.IndexByte(p[:n], '\n'); i >= 0 {
			c.requestDone = true
			c.pending = bytes.Clone(p[i+1 : n])
			n = i + 1
		}
	}

	return n, err //nolint:wrapcheck // Preserve io.EOF for the JSON decoder.
}

type streamOutput struct {
	mu     sync.Mutex
	enc    *json.Encoder
	cancel context.CancelFunc
}

func (out *streamOutput) send(frame proto.Frame) error {
	out.mu.Lock()
	defer out.mu.Unlock()

	if err := out.enc.Encode(frame); err != nil {
		out.cancel()

		return fmt.Errorf("send %s: %w", frame.Kind, err)
	}

	return nil
}

type streamWriter struct {
	out  *streamOutput
	kind string
}

func (w streamWriter) Write(p []byte) (int, error) {
	frame := proto.Frame{}
	frame.Kind, frame.Data = w.kind, p

	if err := w.out.send(frame); err != nil {
		return 0, err
	}

	return len(p), nil
}

func (s *supervisor) stream(conn *sessionConn, args []string) {
	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	out := &streamOutput{mu: sync.Mutex{}, enc: json.NewEncoder(conn), cancel: cancel}

	code, err := s.runStream(ctx, args, conn, out)
	if err != nil {
		_, _ = fmt.Fprintln(streamWriter{out, "stderr"}, err)
	}

	exit := proto.Frame{}
	exit.Kind, exit.Code = exitFrame, code
	_ = out.send(exit)
}

func (s *supervisor) runStream(ctx context.Context, args []string, conn *sessionConn, out *streamOutput) (int, error) {
	dec := json.NewDecoder(conn)

	var mode proto.Frame
	if err := dec.Decode(&mode); err != nil {
		return 1, fmt.Errorf("read stream mode: %w", err)
	}

	if len(args) == 0 || args[0] == "" {
		return 1, errors.New("expected a command")
	}

	s.mu.Lock()
	defaults := s.defaults
	s.mu.Unlock()

	cmd := defaults.command(ctx, args)
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	input, child, err := attachStream(cmd, mode, out)
	if err != nil {
		return 1, err
	}
	defer func() { _ = input.Close() }()

	cmd.Stdin = child
	err = s.start(cmd)
	_ = child.Close()

	if err != nil {
		return 1, err
	}

	if mode.Kind == ttyMode {
		done := make(chan struct{})
		go func() {
			defer close(done)

			_, _ = io.Copy(streamWriter{out, stdoutFrame}, input)
		}()

		defer func() {
			_ = input.SetReadDeadline(time.Now().Add(time.Second))

			<-done
		}()
	}

	go func() {
		defer out.cancel()

		relayInput(ctx, conn, dec, mode.Kind == ttyMode, input, cmd.Process.Pid)
	}()

	err = s.wait(cmd)

	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return 1, err
	}

	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal()), nil
	}

	return cmd.ProcessState.ExitCode(), nil
}

func attachStream(cmd *exec.Cmd, mode proto.Frame, out *streamOutput) (*os.File, *os.File, error) {
	switch mode.Kind {
	case pipeMode:
		cmd.Stdout = streamWriter{out, stdoutFrame}
		cmd.Stderr = streamWriter{out, "stderr"}

		r, w, err := os.Pipe()
		if err != nil {
			return nil, nil, fmt.Errorf("open stdin: %w", err)
		}

		return w, r, nil
	case ttyMode:
		master, tty, err := pty.Open()
		if err != nil {
			return nil, nil, fmt.Errorf("open terminal: %w", err)
		}

		if err := configureTerminal(master, mode); err != nil {
			_ = master.Close()
			_ = tty.Close()

			return nil, nil, err
		}

		cmd.Stdout, cmd.Stderr = tty, tty
		cmd.SysProcAttr.Setpgid = false
		cmd.SysProcAttr.Setsid = true
		cmd.SysProcAttr.Setctty = true

		return master, tty, nil
	default:
		return nil, nil, errors.New("expected tty or pipe")
	}
}

func configureTerminal(master *os.File, f proto.Frame) error {
	// pty.Open calls Fd, which makes the master blocking. Restore deadlines
	// so a descendant holding the slave open cannot stall the final drain.
	if master.SetReadDeadline(time.Time{}) == nil {
		if err := unix.SetNonblock(int(master.Fd()), true); err != nil {
			return fmt.Errorf("configure terminal: %w", err)
		}
	}

	if err := resize(master, f); err != nil {
		return fmt.Errorf("resize terminal: %w", err)
	}

	return nil
}

func resize(master *os.File, f proto.Frame) error {
	raw, err := master.SyscallConn()
	if err != nil {
		return fmt.Errorf("access terminal: %w", err)
	}

	size := &unix.Winsize{Row: f.Height, Col: f.Width, Xpixel: 0, Ypixel: 0}

	var ioctlErr error

	if err := raw.Control(func(fd uintptr) {
		ioctlErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, size)
	}); err != nil {
		return fmt.Errorf("control terminal: %w", err)
	}

	if ioctlErr != nil {
		return fmt.Errorf("set terminal size: %w", ioctlErr)
	}

	return nil
}

// A child may stop reading stdin. Keep receiving signals and disconnects
// without buffering an unbounded amount of input.
func relayInput(ctx context.Context, conn *sessionConn, dec *json.Decoder, tty bool, input *os.File, pid int) {
	writes := make(chan proto.Frame, 1)
	defer close(writes)

	go writeInput(writes, input, tty)

	for {
		var f proto.Frame
		if err := dec.Decode(&f); err != nil || ctx.Err() != nil {
			return
		}

		switch f.Kind {
		case stdinFrame, "eof":
			if !conn.enqueue(ctx, writes, f) {
				return
			}
		case "resize":
			if tty {
				_ = resize(input, f)
			}
		case "signal":
			if f.Code > 0 && f.Code <= 64 {
				_ = unix.Kill(-pid, syscall.Signal(f.Code))
			}
		}
	}
}

func writeInput(writes <-chan proto.Frame, input *os.File, tty bool) {
	for f := range writes {
		if f.Kind == stdinFrame {
			_, _ = input.Write(f.Data)

			continue
		}

		if tty {
			_, _ = input.Write([]byte{4})

			continue
		}

		_ = input.Close()
	}
}

func (c *sessionConn) enqueue(ctx context.Context, writes chan<- proto.Frame, frame proto.Frame) bool {
	for {
		select {
		case writes <- frame:
			return true
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
			// A full stdin pipe also blocks Decode. Check the vsock for
			// hangup without consuming the next frame.
			if file, ok := c.ReadWriteCloser.(*os.File); ok && disconnected(file) {
				return false
			}
		}
	}
}

func disconnected(file *os.File) bool {
	raw, err := file.SyscallConn()
	if err != nil {
		return true
	}

	var closed bool

	err = raw.Control(func(fd uintptr) {
		if fd > math.MaxInt32 {
			closed = true

			return
		}

		fds := []unix.PollFd{{Fd: int32(fd), Events: 0, Revents: 0}}
		n, _ := unix.Poll(fds, 0)
		closed = n > 0
	})

	return err != nil || closed
}
