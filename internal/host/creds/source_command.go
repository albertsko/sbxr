package creds

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	defaultCommandTimeout = 5 * time.Second
	maxCommandTimeout     = 30 * time.Second
	commandCleanupTimeout = time.Second
)

type commandSource struct {
	argv    []string
	timeout time.Duration
}

type commandReadResult struct {
	value []byte
	err   error
}

// NewCommandSource returns a source that runs one direct argv with a bounded timeout.
func NewCommandSource(argv []string, timeout time.Duration) (Source, error) {
	if len(argv) == 0 || argv[0] == "" || !filepath.IsAbs(argv[0]) {
		return nil, errors.New("credential command executable must be an absolute path")
	}

	for _, argument := range argv {
		if strings.IndexByte(argument, 0) >= 0 {
			return nil, errors.New("credential command arguments must not contain NUL")
		}
	}

	if timeout == 0 {
		timeout = defaultCommandTimeout
	}

	if timeout < 0 || timeout > maxCommandTimeout {
		return nil, errors.New("credential command timeout must be between zero and 30 seconds")
	}

	return &commandSource{argv: slices.Clone(argv), timeout: timeout}, nil
}

func (s *commandSource) Resolve(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	command := exec.CommandContext(ctx, s.argv[0], s.argv[1:]...) //nolint:gosec // Validated argv runs directly without a shell.
	command.Stdin = nil
	command.Stderr = io.Discard
	command.Env = []string{"LANG=C", "LC_ALL=C", "PATH=/usr/bin:/bin"}
	command.SysProcAttr = new(syscall.SysProcAttr)
	command.SysProcAttr.Setpgid = true

	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, newFailure(codeUnavailable)
	}

	command.Stdout = writer
	if err := command.Start(); err != nil {
		_ = reader.Close()
		_ = writer.Close()

		return nil, newFailure(codeCommandFailed)
	}

	_ = writer.Close()

	readDone := make(chan commandReadResult, 1)

	go func() {
		value, readErr := io.ReadAll(io.LimitReader(reader, defaultMaxValueBytes+1))
		readDone <- commandReadResult{value: value, err: readErr}
	}()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- command.Wait()
	}()

	result, canceled, waitErr := collectCommand(ctx, command, reader, readDone, waitDone)
	if canceled {
		clear(result.value)
		return nil, newFailure(codeTimeout)
	}

	if result.err != nil {
		clear(result.value)
		return nil, newFailure(codeUnavailable)
	}

	if len(result.value) > defaultMaxValueBytes {
		clear(result.value)
		return nil, newFailure(codeInvalidValue)
	}

	if waitErr != nil {
		clear(result.value)
		return nil, newFailure(codeCommandFailed)
	}

	return trimOneLineEnding(result.value), nil
}

func collectCommand(
	ctx context.Context,
	command *exec.Cmd,
	reader *os.File,
	readDone <-chan commandReadResult,
	waitDone <-chan error,
) (commandReadResult, bool, error) {
	var (
		result  commandReadResult
		waitErr error
	)

	readFinished := false
	waitFinished := false
	canceled := false

	for !readFinished || !waitFinished {
		select {
		case result = <-readDone:
			readFinished = true

			if result.err != nil || len(result.value) > defaultMaxValueBytes {
				killCommandGroup(command)
			}
		case waitErr = <-waitDone:
			waitFinished = true

			killCommandGroup(command)
		case <-ctx.Done():
			canceled = true

			killCommandGroup(command)
		}

		if waitFinished && !readFinished {
			timer := time.NewTimer(commandCleanupTimeout)
			select {
			case result = <-readDone:
				readFinished = true
			case <-timer.C:
				_ = reader.Close()
				result = <-readDone
				readFinished = true
			}

			timer.Stop()
		}
	}

	_ = reader.Close()

	return result, canceled, waitErr
}

func killCommandGroup(command *exec.Cmd) {
	if command.Process == nil {
		return
	}

	_ = unix.Kill(-command.Process.Pid, unix.SIGKILL)
	_ = command.Process.Kill()
}
