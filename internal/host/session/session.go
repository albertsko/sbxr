// Package session streams a command between the CLI and a running guest.
package session

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"github.com/albertsko/sbxr/internal/proto"
)

// Run takes ownership of conn and returns the guest command's exit status.
func Run(ctx context.Context, conn net.Conn, args []string, in io.Reader, out, diag io.Writer) (code int, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer func() { _ = conn.Close() }()

	if err := ctx.Err(); err != nil {
		return 1, fmt.Errorf("start command: %w", err)
	}

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	signals := make(chan os.Signal, 16)

	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT,
		syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGWINCH)
	defer signal.Stop(signals)

	mode := proto.Frame{}
	mode.Kind = "pipe"

	fd := terminal(in)
	if fd >= 0 && terminal(out) >= 0 {
		state, rawErr := term.MakeRaw(fd)
		if rawErr != nil {
			return 1, fmt.Errorf("set terminal raw mode: %w", rawErr)
		}

		defer func() {
			if restoreErr := term.Restore(fd, state); restoreErr != nil {
				code, err = 1, errors.Join(err, fmt.Errorf("restore terminal: %w", restoreErr))
			}
		}()

		mode = dimensions(fd)
		mode.Kind = "tty"
	}

	request := proto.Request{}
	request.Op, request.Args = proto.OpStream, args

	enc := json.NewEncoder(conn)
	if err := enc.Encode(request); err != nil {
		return 1, fmt.Errorf("send command: %w", errors.Join(err, context.Cause(ctx)))
	}

	if err := enc.Encode(mode); err != nil {
		return 1, fmt.Errorf("send terminal mode: %w", errors.Join(err, context.Cause(ctx)))
	}

	// Each encoder writes a whole frame in one concurrent-safe Conn.Write.
	go forwardSignals(ctx, cancel, json.NewEncoder(conn), signals, fd, mode.Kind == "tty")

	done := make(chan struct{})
	go func() {
		defer close(done)

		if err := sendInput(ctx, enc, in); err != nil {
			cancel(fmt.Errorf("forward stdin: %w", err))
		}
	}()

	code, err = receive(conn, out, diag)
	if cause := context.Cause(ctx); err != nil && cause != nil {
		err = fmt.Errorf("command stream: %w", cause)
	}

	cancel(nil)
	// Don't leave a terminal reader behind to consume the next command.
	if _, ok := in.(*os.File); ok {
		<-done
	}

	return code, err
}

func terminal(stream any) int {
	if file, ok := stream.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		return int(file.Fd())
	}

	return -1
}

func dimensions(fd int) proto.Frame {
	frame := proto.Frame{}
	frame.Kind = "resize"

	size, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err == nil {
		frame.Width, frame.Height = size.Col, size.Row
	}

	return frame
}

func forwardSignals(ctx context.Context, cancel context.CancelCauseFunc, enc *json.Encoder, signals <-chan os.Signal, fd int, tty bool) {
	for {
		select {
		case <-ctx.Done():
			return
		case sig := <-signals:
			frame := proto.Frame{}
			frame.Kind = "signal"

			// The guest uses Linux signal numbers even on macOS hosts.
			switch sig {
			case syscall.SIGWINCH:
				if !tty {
					continue
				}

				frame = dimensions(fd)
			case syscall.SIGUSR1:
				frame.Code = 10
			case syscall.SIGUSR2:
				frame.Code = 12
			default:
				number, _ := sig.(syscall.Signal)
				frame.Code = int(number)
			}

			if err := enc.Encode(frame); err != nil {
				cancel(fmt.Errorf("forward signal: %w", err))

				return
			}
		}
	}
}

func sendInput(ctx context.Context, enc *json.Encoder, in io.Reader) error {
	buf := make([]byte, 32<<10)
	file, _ := in.(*os.File)

	for ctx.Err() == nil {
		if file != nil {
			fd := file.Fd()
			if fd > math.MaxInt32 {
				return fmt.Errorf("invalid stdin descriptor: %d", fd)
			}

			fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN, Revents: 0}}

			n, err := unix.Poll(fds, 100)
			if errors.Is(err, unix.EINTR) || n == 0 {
				continue
			}

			if err != nil {
				return fmt.Errorf("poll stdin: %w", err)
			}
		}

		n, err := in.Read(buf)
		if n > 0 {
			frame := proto.Frame{}

			frame.Kind, frame.Data = "stdin", buf[:n]
			if sendErr := enc.Encode(frame); sendErr != nil {
				return fmt.Errorf("send bytes: %w", sendErr)
			}
		}

		if errors.Is(err, io.EOF) {
			frame := proto.Frame{}

			frame.Kind = "eof"
			if err := enc.Encode(frame); err != nil {
				return fmt.Errorf("send EOF: %w", err)
			}

			return nil
		}

		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
	}

	return nil
}

func receive(conn net.Conn, out, diag io.Writer) (int, error) {
	lines := bufio.NewScanner(conn)
	lines.Buffer(nil, 1<<20)

	for lines.Scan() {
		var frame proto.Frame
		if err := json.Unmarshal(lines.Bytes(), &frame); err != nil {
			return 1, fmt.Errorf("decode guest output: %w", err)
		}

		var dst io.Writer

		switch frame.Kind {
		case "stdout":
			dst = out
		case "stderr":
			dst = diag
		case "exit":
			if frame.Code < 0 || frame.Code > 255 {
				return 1, fmt.Errorf("invalid guest exit status %d", frame.Code)
			}

			return frame.Code, nil
		default:
			return 1, fmt.Errorf("unexpected guest frame %q", frame.Kind)
		}

		if _, err := dst.Write(frame.Data); err != nil {
			return 1, fmt.Errorf("write guest %s: %w", frame.Kind, err)
		}
	}

	if err := lines.Err(); err != nil {
		return 1, fmt.Errorf("read guest output: %w", err)
	}

	return 1, errors.New("guest disconnected before reporting exit status")
}
