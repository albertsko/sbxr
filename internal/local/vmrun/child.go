package vmrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"

	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// Child receives boot parameters and disk ownership through private inherited descriptors.
func Child() error {
	params := os.NewFile(3, "boot parameters")
	lifetime := os.NewFile(4, "parent lifetime")
	lock := os.NewFile(5, "disk lock")

	defer func() { _ = params.Close() }()
	defer func() { _ = lifetime.Close() }()
	defer func() { _ = lock.Close() }()

	if _, err := lock.Stat(); err != nil {
		return fmt.Errorf("missing inherited disk lock: %w", err)
	}

	finished := make(chan struct{})
	defer close(finished)

	go func() {
		_, _ = io.Copy(io.Discard, lifetime)

		select {
		case <-finished:
			return
		default:
		}

		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	}()

	var cfg vmm.Config
	if err := guestapi.ReadFrame(params, &cfg); err != nil {
		return fmt.Errorf("read private boot parameters: %w", err)
	}

	if err := vmm.Run(cfg); err != nil {
		return fmt.Errorf("run VM: %w", err)
	}

	return nil
}

func launchChild(
	ctx context.Context,
	executable string,
	mode string,
	lock *os.File,
	cfg vmm.Config,
	network ...*os.File,
) (*exec.Cmd, func(), error) {
	if lock == nil {
		return nil, nil, errors.New("install requires the held disk lock")
	}

	params, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("create boot pipe: %w", err)
	}

	defer func() { _ = params.Close() }()
	defer func() { _ = writer.Close() }()

	lifetime, parent, err := os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("create lifetime pipe: %w", err)
	}

	defer func() { _ = lifetime.Close() }()

	child := exec.CommandContext(ctx, executable, "__vm", mode)

	child.ExtraFiles = append([]*os.File{params, lifetime, lock}, network...)
	child.Stdout, child.Stderr = os.Stdout, os.Stderr

	child.SysProcAttr = childAttributes()

	releaseThread, err := startChild(child)
	if err != nil {
		releaseThread()

		_ = parent.Close()

		return nil, nil, fmt.Errorf("start VM child: %w", err)
	}

	if err := guestapi.WriteFrame(writer, cfg); err != nil {
		_ = parent.Close()
		_ = child.Process.Kill()
		_ = child.Wait()

		releaseThread()

		return nil, nil, fmt.Errorf("send boot parameters: %w", err)
	}

	return child, func() { _ = parent.Close(); releaseThread() }, nil
}
