// Command sbxr-build writes an initramfs, runtime manifest, or host archive to stdout.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/albertsko/sbxr/internal/build"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 2 && args[0] == "archive" {
		if err := build.Archive(os.Stdout, os.DirFS(args[1])); err != nil {
			return fmt.Errorf("package runtime: %w", err)
		}

		return nil
	}

	if len(args) == 5 && args[0] == "manifest" {
		if runtime.GOOS == "linux" {
			if err := build.VerifyLinux(args[1], runtime.GOARCH); err != nil {
				return fmt.Errorf("verify Linux runtime: %w", err)
			}
		}

		data, err := build.Manifest(os.DirFS(args[1]), runtime.GOOS+"-"+runtime.GOARCH, args[2], args[3], args[4])
		if err != nil {
			return fmt.Errorf("create manifest: %w", err)
		}

		return output(data)
	}

	if len(args) != 0 {
		return errors.New("usage: sbxr-build [archive DIR | manifest DIR VERSION KERNEL LIBKRUN]")
	}

	guest, err := io.ReadAll(os.Stdin)
	if err != nil {
		return fmt.Errorf("read guest: %w", err)
	}

	return output(build.Initramfs(guest))
}

func output(data []byte) error {
	if _, err := os.Stdout.Write(data); err != nil {
		return fmt.Errorf("write artifact: %w", err)
	}

	return nil
}
