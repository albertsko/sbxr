package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/charmbracelet/x/term"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

//nolint:unused // Retained SIGWINCH primitive for the replacement VM shell command.
func watchShellSize(
	ctx context.Context,
	input io.Reader,
	last guestapi.ShellResize,
	send func(context.Context, guestapi.ShellResize) bool,
) func() {
	file, ok := input.(interface{ Fd() uintptr })
	if !ok || !term.IsTerminal(file.Fd()) {
		return func() {}
	}

	ctx, cancel := context.WithCancel(ctx)
	changes := make(chan os.Signal, 1)
	signal.Notify(changes, syscall.SIGWINCH)

	done := make(chan struct{})

	go func() {
		defer close(done)

		// Sample after subscribing too: the terminal may have changed while the shell was opening.
		for {
			next := last

			next.Rows, next.Columns = terminalSize(input)
			if next.Rows != 0 && next.Columns != 0 && next != last && send(ctx, next) {
				last = next
			}

			select {
			case <-changes:
			case <-ctx.Done():
				return
			}
		}
	}()

	return func() {
		signal.Stop(changes)
		cancel()
		<-done
	}
}

//nolint:unused // Used by the retained SIGWINCH primitive.
func terminalSize(input io.Reader) (uint16, uint16) {
	file, ok := input.(interface{ Fd() uintptr })
	if !ok || !term.IsTerminal(file.Fd()) {
		return 0, 0
	}

	width, height, err := term.GetSize(file.Fd())
	if err != nil || width < 0 || height < 0 {
		return 0, 0
	}

	return uint16(min(height, int(^uint16(0)))), uint16(min(width, int(^uint16(0))))
}
