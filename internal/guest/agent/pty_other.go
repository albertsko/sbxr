//go:build !linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/albertsko/sbxr/internal/guest/workload"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

type ptyProcess struct{}

func startPTY(context.Context, *workload.Children, string, guestapi.ShellResize) (*ptyProcess, error) {
	return nil, fmt.Errorf("start PTY: %w", errors.ErrUnsupported)
}

func (*ptyProcess) bridge(net.Conn) error {
	return fmt.Errorf("bridge PTY: %w", errors.ErrUnsupported)
}

func (*ptyProcess) resize(guestapi.ShellResize) error {
	return fmt.Errorf("resize PTY: %w", errors.ErrUnsupported)
}

func (*ptyProcess) close() {}

func watchExecDisconnect(context.Context, net.Conn, func()) func() { return func() {} }
