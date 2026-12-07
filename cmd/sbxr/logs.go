package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

const (
	consoleTick   = 200 * time.Millisecond
	consoleWindow = 64 // Bytes kept before the read offset to detect a rewrite between ticks.
)

func logsCommand() *cobra.Command {
	var follow bool

	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{
		Use:   "logs NAME",
		Short: "Print a VM console log",
		Long: "Print a VM console log from the beginning. " +
			"With -f, keep following it across VM restarts until interrupted. " +
			"A restart that rewrites the same leading bytes between two 200 ms polls can hide that repeated prefix.",
		Args: cobra.ExactArgs(1),
	}
	command.Flags().BoolVarP(&follow, "follow", "f", false, "Follow the log until interrupted")
	command.RunE = func(command *cobra.Command, args []string) error {
		store, err := commandStore()
		if err != nil {
			return err
		}

		if _, err := store.Read(args[0]); err != nil {
			return fmt.Errorf("read VM: %w", err)
		}

		path := filepath.Join(store.State, "vms", args[0], "console.log")

		return copyConsole(command.Context(), command.OutOrStdout(), path, follow)
	}

	return command
}

// copyConsole copies the console log from its beginning. A missing log has no output yet.
// With follow, it polls until ctx ends and restarts from offset 0 after truncation or replacement.
func copyConsole(ctx context.Context, output io.Writer, path string, follow bool) error {
	console := consoleFile{path: path, output: output}
	defer console.close()

	ticker := time.NewTicker(consoleTick)
	defer ticker.Stop()

	for {
		if err := console.poll(); err != nil {
			return err
		}

		if !follow {
			return nil
		}

		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type consoleFile struct {
	path   string
	output io.Writer
	//exhaustruct:optional
	file *os.File
	//exhaustruct:optional
	offset int64
	//exhaustruct:optional
	window []byte // The bytes just before offset, as last copied.
}

func (c *consoleFile) poll() error {
	if c.file != nil {
		if err := c.copyNew(); err != nil {
			return err
		}

		replaced, err := c.replaced()
		if err != nil || !replaced {
			return err
		}

		c.close()
	}

	if err := c.open(); err != nil || c.file == nil {
		return err
	}

	return c.copyNew()
}

func (c *consoleFile) open() error {
	file, err := os.OpenFile(c.path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf("console log %s must be a regular file, not a symlink", c.path)
	}

	if err != nil {
		return fmt.Errorf("open console log: %w", err)
	}

	info, err := file.Stat()
	if err != nil {
		_ = file.Close()

		return fmt.Errorf("inspect console log: %w", err)
	}

	if !info.Mode().IsRegular() {
		_ = file.Close()

		return fmt.Errorf("console log %s must be a regular file", c.path)
	}

	c.file, c.offset, c.window = file, 0, nil

	return nil
}

// replaced reports whether the path now names a different file than the open one.
func (c *consoleFile) replaced() (bool, error) {
	current, err := os.Lstat(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("inspect console log: %w", err)
	}

	opened, err := c.file.Stat()
	if err != nil {
		return false, fmt.Errorf("inspect console log: %w", err)
	}

	return !os.SameFile(current, opened), nil
}

func (c *consoleFile) copyNew() error {
	info, err := c.file.Stat()
	if err != nil {
		return fmt.Errorf("inspect console log: %w", err)
	}

	if !c.windowMatches() {
		c.offset, c.window = 0, nil
	}

	copied, err := io.Copy(c, io.NewSectionReader(c.file, c.offset, info.Size()-c.offset))
	c.offset += copied

	if err != nil {
		return fmt.Errorf("copy console log: %w", err)
	}

	return nil
}

// windowMatches reports false after a truncation or a rewrite of the bytes before the offset.
func (c *consoleFile) windowMatches() bool {
	if len(c.window) == 0 {
		return true
	}

	current := make([]byte, len(c.window))
	if _, err := c.file.ReadAt(current, c.offset-int64(len(c.window))); err != nil {
		return false
	}

	return bytes.Equal(current, c.window)
}

// Write forwards copied bytes to the output and keeps the last consoleWindow of them.
func (c *consoleFile) Write(data []byte) (int, error) {
	written, err := c.output.Write(data)
	c.window = append(c.window, data[:written]...)
	c.window = c.window[max(0, len(c.window)-consoleWindow):]

	if err != nil {
		return written, fmt.Errorf("write console output: %w", err)
	}

	return written, nil
}

func (c *consoleFile) close() {
	if c.file != nil {
		_ = c.file.Close()
		c.file = nil
	}
}
