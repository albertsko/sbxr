package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/albertsko/sbxr/internal/local/vmrun"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

type commandExitError int

func (code commandExitError) Error() string {
	return fmt.Sprintf("command exited with status %d", code)
}

func shellCommand() *cobra.Command {
	command := execCommand()
	command.Use = "shell NAME"
	command.Short = "Open an image shell in a VM"
	command.Args = cobra.ExactArgs(1)

	return command
}

func execCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra uses default command behavior.
	return &cobra.Command{
		Use:   "exec NAME -- CMD [ARG...]",
		Short: "Execute a command in a VM",
		Args:  cobra.MinimumNArgs(2),
		RunE:  runExec,
	}
}

func runExec(command *cobra.Command, args []string) error {
	store, err := commandStore()
	if err != nil {
		return fmt.Errorf("exec: %w", err)
	}

	setup := proto.ExecRequest{Argv: args[1:], TTY: false, Rows: 0, Cols: 0, Shell: command.Name() == "shell"}

	input := command.InOrStdin()
	if file, ok := input.(interface{ Fd() uintptr }); ok && execTerminal(input, command.OutOrStdout()) {
		setup.TTY = true

		setup.Rows, setup.Cols = terminalSize(input)
		if setup.Rows == 0 || setup.Cols == 0 {
			setup.Rows = 24
			setup.Cols = 80
		}

		state, err := term.MakeRaw(file.Fd())
		if err != nil {
			return fmt.Errorf("set terminal raw mode: %w", err)
		}

		defer func() { _ = term.Restore(file.Fd(), state) }()
	}

	conn, err := vmrun.Exec(command.Context(), store, args[0], setup)
	if err != nil {
		return fmt.Errorf("exec: %w", err)
	}

	defer func() { _ = conn.Close() }()

	stop := context.AfterFunc(command.Context(), func() { _ = conn.Close() })
	defer stop()

	var mu sync.Mutex

	send := func(frame proto.ExecFrame) error {
		mu.Lock()
		defer mu.Unlock()

		return proto.WriteExecFrame(conn, frame)
	}

	resize := watchShellSize(
		command.Context(),
		input,
		guestapi.ShellResize{Rows: setup.Rows, Columns: setup.Cols},
		func(_ context.Context, size guestapi.ShellResize) bool {
			data := make([]byte, 4)
			binary.BigEndian.PutUint16(data, size.Rows)
			binary.BigEndian.PutUint16(data[2:], size.Columns)

			return send(proto.ExecFrame{Type: 5, Data: data}) == nil
		},
	)
	defer resize()

	return execStream(conn, input, command.OutOrStdout(), command.ErrOrStderr(), send)
}

func execStream(
	conn io.ReadWriteCloser,
	input io.Reader,
	stdout, stderr io.Writer,
	send func(proto.ExecFrame) error,
) error {
	var (
		mu       sync.Mutex
		inputErr error
	)

	go func() {
		err := sendExecInput(input, send, func(err error) {
			mu.Lock()
			inputErr = err
			mu.Unlock()
		})
		if err != nil {
			_ = conn.Close()
		}
	}()

	outputErr := receiveExecOutput(conn, stdout, stderr)

	mu.Lock()
	defer mu.Unlock()

	return errors.Join(inputErr, outputErr)
}

func sendExecInput(input io.Reader, send func(proto.ExecFrame) error, readFailed func(error)) error {
	buffer := make([]byte, 32<<10)
	for {
		n, err := input.Read(buffer)
		if err != nil && !errors.Is(err, io.EOF) {
			readFailed(fmt.Errorf("read command input: %w", err))
		}

		if n > 0 {
			if sendErr := send(proto.ExecFrame{Type: 1, Data: buffer[:n]}); sendErr != nil &&
				(err == nil || errors.Is(err, io.EOF)) {
				return nil // The command can exit successfully without consuming all stdin.
			}
		}

		if errors.Is(err, io.EOF) {
			_ = send(proto.ExecFrame{Type: 2, Data: nil})

			return nil
		}

		if err != nil {
			return fmt.Errorf("read command input: %w", err)
		}
	}
}

func receiveExecOutput(reader io.Reader, stdout, stderr io.Writer) error {
	for {
		frame, err := proto.ReadExecFrame(reader)
		if err != nil {
			return fmt.Errorf("exec: %w", err)
		}

		switch frame.Type {
		case 3:
			_, err = stdout.Write(frame.Data)
		case 4, 7:
			_, err = stderr.Write(frame.Data)
		case 6:
			code := binary.BigEndian.Uint32(frame.Data)
			if code == 0 {
				return nil
			}

			if code > 255 {
				return fmt.Errorf("invalid command exit status %d", code)
			}

			return commandExitError(code)
		default:
			return fmt.Errorf("unexpected exec frame %d", frame.Type)
		}

		if err != nil {
			return fmt.Errorf("write command output: %w", err)
		}
	}
}

func execTerminal(input io.Reader, output io.Writer) bool {
	file, ok := input.(interface{ Fd() uintptr })
	out, outputOK := output.(interface{ Fd() uintptr })

	return ok && outputOK && term.IsTerminal(file.Fd()) && term.IsTerminal(out.Fd())
}
