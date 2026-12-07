package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

const (
	consoleTick   = 200 * time.Millisecond
	consoleWindow = 64 // Bytes kept before the read offset to detect a rewrite between ticks.
	consoleChunk  = 64 << 10
)

func logsCommand() *cobra.Command {
	var follow bool

	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{
		Use:   "logs NAME",
		Short: "Print a VM console log",
		Long: "Print a VM console log from the beginning. " +
			"With -f, keep following it across VM restarts until interrupted. " +
			"Follow mode polls every 200 ms and detects a restart when the log shrinks below the printed length, " +
			"is replaced, or changes in the last up to 64 printed bytes. " +
			"If a restart regrows the log to at least the printed length within one poll " +
			"and those bytes match, the new output before that point is not printed.",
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

		return copyConsole(command.Context(), command.OutOrStdout(), store.ConsolePath(args[0]), follow)
	}

	return command
}

// copyConsole copies the console log from its beginning. A missing log has no output yet.
// With follow, it polls until ctx ends and restarts from offset 0 after truncation or replacement.
func copyConsole(ctx context.Context, output io.Writer, path string, follow bool) error {
	console := newConsoleFile(path, output)
	defer console.close()

	if err := console.poll(ctx); err != nil || !follow {
		return err
	}

	ticker := time.NewTicker(consoleTick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}

		if err := console.poll(ctx); err != nil {
			return err
		}
	}
}

type consoleFile struct {
	path   string
	output io.Writer
	buffer []byte
	window []byte // The last bytes printed before offset, at most consoleWindow.
	//exhaustruct:optional
	file *os.File
	//exhaustruct:optional
	offset int64
}

func newConsoleFile(path string, output io.Writer) *consoleFile {
	return &consoleFile{
		path:   path,
		output: output,
		buffer: make([]byte, consoleChunk),
		window: make([]byte, 0, consoleWindow),
	}
}

func (c *consoleFile) poll(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	default:
	}

	if c.file != nil {
		if err := c.copyNew(ctx); err != nil {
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

	return c.copyNew(ctx)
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

	c.file, c.offset, c.window = file, 0, c.window[:0]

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

// copyNew prints the bytes after offset in bounded chunks and stops between chunks once ctx ends.
func (c *consoleFile) copyNew(ctx context.Context) error {
	info, err := c.file.Stat()
	if err != nil {
		return fmt.Errorf("inspect console log: %w", err)
	}

	restarted, err := c.restarted(info.Size())
	if err != nil {
		return err
	}

	if restarted {
		c.offset, c.window = 0, c.window[:0]
	}

	for c.offset < info.Size() && ctx.Err() == nil {
		read, err := c.file.ReadAt(c.buffer[:min(consoleChunk, info.Size()-c.offset)], c.offset)

		written, writeErr := c.output.Write(c.buffer[:read])
		c.remember(c.buffer[:written])
		c.offset += int64(written)

		if writeErr == nil && written != read {
			writeErr = io.ErrShortWrite
		}

		if writeErr != nil {
			return fmt.Errorf("write console output: %w", writeErr)
		}

		if errors.Is(err, io.EOF) {
			return nil // The log shrank during the copy. The next poll restarts it.
		}

		if err != nil {
			return fmt.Errorf("read console log: %w", err)
		}
	}

	return nil
}

// restarted reports whether the log shrank below offset or the bytes printed just before offset changed.
func (c *consoleFile) restarted(size int64) (bool, error) {
	if size < c.offset {
		return true, nil
	}

	if len(c.window) == 0 {
		return false, nil
	}

	current := make([]byte, len(c.window))

	_, err := c.file.ReadAt(current, c.offset-int64(len(c.window)))
	if errors.Is(err, io.EOF) {
		return true, nil // The log shrank after the size was read.
	}

	if err != nil {
		return false, fmt.Errorf("read console log: %w", err)
	}

	return !bytes.Equal(current, c.window), nil
}

// remember keeps the last consoleWindow printed bytes in the window's fixed capacity.
func (c *consoleFile) remember(data []byte) {
	if len(data) >= consoleWindow {
		c.window = append(c.window[:0], data[len(data)-consoleWindow:]...)

		return
	}

	keep := min(len(c.window), consoleWindow-len(data))
	copy(c.window, c.window[len(c.window)-keep:])
	c.window = append(c.window[:keep], data...)
}

func (c *consoleFile) close() {
	if c.file != nil {
		_ = c.file.Close()
		c.file = nil
	}
}
