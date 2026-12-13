package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
)

func newLogs() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = "logs [NAME]"
	cmd.Short = "Read the current or last boot's console"
	cmd.Example = "  sbxr logs dev -f"
	cmd.Args = cobra.MaximumNArgs(1)
	follow := cmd.Flags().BoolP("follow", "f", false, "Keep reading across boots until interrupted")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		store, name, err := selected(args)
		if err != nil {
			return err
		}

		path := filepath.Join(store.Dir(name), "console.log")

		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()

		var cursor consoleCursor
		for {
			if err := cursor.read(path, cmd.OutOrStdout()); err != nil {
				return err
			}

			if !*follow {
				return nil
			}

			select {
			case <-cmd.Context().Done():
				return nil
			case <-ticker.C:
			}
		}
	}

	return cmd
}

type consoleCursor struct {
	file   os.FileInfo
	offset int64
	tail   []byte
}

func (c *consoleCursor) read(path string, out io.Writer) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		*c = consoleCursor{}
		return nil
	}

	if err != nil {
		return fmt.Errorf("open console: %w", err)
	}

	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("inspect console: %w", err)
	}

	// A reboot may truncate and refill the same file between polls.
	if !os.SameFile(info, c.file) || info.Size() < c.offset || !c.matches(f) {
		*c = consoleCursor{file: info, offset: 0, tail: nil}
	}

	if c.offset == info.Size() {
		return nil
	}

	n, err := io.Copy(out, io.NewSectionReader(f, c.offset, info.Size()-c.offset))
	if err != nil {
		return fmt.Errorf("stream console: %w", err)
	}

	c.offset += n

	c.tail = make([]byte, min(c.offset, 64))
	if _, err := f.ReadAt(c.tail, c.offset-int64(len(c.tail))); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read console tail: %w", err)
	}

	return nil
}

func (c *consoleCursor) matches(f *os.File) bool {
	buf := make([]byte, len(c.tail))
	_, err := f.ReadAt(buf, c.offset-int64(len(c.tail)))

	return err == nil && bytes.Equal(buf, c.tail)
}
