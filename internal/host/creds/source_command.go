package creds

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	defaultCommandTimeout             = 5 * time.Second
	maxCommandTimeout                 = 30 * time.Second
	commandCleanupTimeout             = time.Second
	commandEnvironmentLanguage        = "LANG=C"
	commandEnvironmentLocale          = "LC_ALL=C"
	commandEnvironmentPath            = "PATH=/usr/bin:/bin"
	commandHomeVariable               = "HOME"
	commandUserVariable               = "USER"
	commandLognameVariable            = "LOGNAME"
	commandTemporaryDirectoryVariable = "TMPDIR"
	commandRuntimeDirectoryVariable   = "XDG_RUNTIME_DIR"
	commandBusAddressVariable         = "DBUS_SESSION_BUS_ADDRESS"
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
// The explicit environment always contains LANG, LC_ALL, and PATH. It adds HOME,
// USER, and LOGNAME from passwd, TMPDIR on macOS, and XDG_RUNTIME_DIR and
// DBUS_SESSION_BUS_ADDRESS on Linux when available. It inherits no other variables.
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

	//nolint:gosec // Validated argv runs directly without a shell.
	command := exec.CommandContext(
		ctx,
		s.argv[0],
		s.argv[1:]...)
	command.Stdin = nil
	command.Stderr = io.Discard
	command.Env = commandEnvironment()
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

func commandEnvironment() []string {
	var home, username string

	account, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err == nil {
		home = account.HomeDir
		username = account.Username
	}

	return buildCommandEnvironment(runtime.GOOS, home, username, os.LookupEnv, commandSocketExists)
}

func buildCommandEnvironment(
	goos string,
	home string,
	username string,
	lookupEnv func(string) (string, bool),
	socketExists func(string) bool,
) []string {
	environment := []string{commandEnvironmentLanguage, commandEnvironmentLocale, commandEnvironmentPath}
	environment = appendCommandEnvironment(environment, commandHomeVariable, home)
	environment = appendCommandEnvironment(environment, commandUserVariable, username)
	environment = appendCommandEnvironment(environment, commandLognameVariable, username)

	switch goos {
	case "darwin":
		if temporaryDirectory, ok := lookupEnv(commandTemporaryDirectoryVariable); ok {
			environment = appendCommandEnvironment(environment, commandTemporaryDirectoryVariable, temporaryDirectory)
		}
	case "linux":
		runtimeDirectory, _ := lookupEnv(commandRuntimeDirectoryVariable)
		environment = appendCommandEnvironment(environment, commandRuntimeDirectoryVariable, runtimeDirectory)

		busAddress, busAddressSet := lookupEnv(commandBusAddressVariable)
		if !busAddressSet && runtimeDirectory != "" && socketExists(filepath.Join(runtimeDirectory, "bus")) {
			busAddress = "unix:path=" + filepath.Join(runtimeDirectory, "bus")
		}

		environment = appendCommandEnvironment(environment, commandBusAddressVariable, busAddress)
	}

	return environment
}

func appendCommandEnvironment(environment []string, name, value string) []string {
	if value == "" || strings.IndexByte(value, 0) >= 0 {
		return environment
	}

	return append(environment, name+"="+value)
}

func commandSocketExists(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.Mode().Type() == os.ModeSocket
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
