package main

import (
	"context"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func watchShellSize(ctx context.Context, input io.Reader, addr net.Addr, last api.HostShellResizeRequest) func() {
	file, ok := input.(interface{ Fd() uintptr })
	if last.Capability == "" || !ok || !term.IsTerminal(file.Fd()) {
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
			if next.Rows != 0 && next.Columns != 0 && next != last && sendShellSize(ctx, addr, next) {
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

// Resize is best effort and must never start a daemon or block raw stream teardown.
func sendShellSize(ctx context.Context, addr net.Addr, size api.HostShellResizeRequest) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, addr.Network(), addr.String())
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	const id jsonrpc.ID = 1
	if err := jsonrpc.NewWriter(conn).WriteRequest(id, api.MethodHostShellResize, size); err != nil {
		return false
	}

	return jsonrpc.NewReader(conn).ReadResponse(id, &struct{}{}) == nil
}
