package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"syscall"

	"github.com/albertsko/sbxr/internal/host/vmm"
)

func runVM(args []string, stderr io.Writer) error {
	if len(args) != 1 {
		_, _ = fmt.Fprintln(stderr, "usage: sbxr __vm <config-file>")
		return errUsage
	}

	file, err := openVMConfig(args[0])
	if err != nil {
		return err
	}
	defer func() {
		_ = file.Close()
	}()

	cfg, err := vmm.LoadConfig(file)
	if err != nil {
		return fmt.Errorf("load VMM config: %w", err)
	}

	if err := vmm.Run(cfg); err != nil {
		return fmt.Errorf("run VM: %w", err)
	}

	return nil
}

func openVMConfig(path string) (*os.File, error) {
	file, err := os.Open(path) //nolint:gosec // The hidden command verifies the opened file's mode and owner.
	if err != nil {
		return nil, fmt.Errorf("open VMM config: %w", err)
	}

	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("stat VMM config: %w", err)
	}

	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, errors.New("VMM config is not a regular file")
	}

	if info.Mode().Perm() != 0o600 {
		_ = file.Close()
		return nil, fmt.Errorf("VMM config mode is %04o, want 0600", info.Mode().Perm())
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		_ = file.Close()
		return nil, errors.New("cannot determine VMM config owner")
	}

	uid, err := currentUID()
	if err != nil {
		_ = file.Close()

		return nil, err
	}

	if stat.Uid != uid {
		_ = file.Close()
		return nil, fmt.Errorf("VMM config owner is UID %d, want %d", stat.Uid, os.Getuid())
	}

	return file, nil
}

func currentUID() (uint32, error) {
	uid := os.Getuid()
	if uid < 0 || uint64(uid) > math.MaxUint32 {
		return 0, fmt.Errorf("process UID %d does not fit uint32", uid)
	}

	return uint32(uid), nil
}
