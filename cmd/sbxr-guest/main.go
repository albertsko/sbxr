// Command sbxr-guest runs the control agent inside an sbxr guest.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/albertsko/sbxr/internal/guest/agent"
	"github.com/albertsko/sbxr/internal/guest/boot"
	"github.com/albertsko/sbxr/internal/guest/workload"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const logKeyError = "error"

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	if os.Getpid() == 1 {
		if err := boot.Init(func() error { return runAgent(context.Background(), logger) }); err != nil {
			fmt.Fprintln(os.Stderr, "guest init:", err)
		}

		boot.Stop()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	if err := runAgent(ctx, logger); err != nil {
		stop()
		logger.ErrorContext(ctx, "guest agent stopped", logKeyError, err)
		os.Exit(1)
	}

	stop()
}

func runAgent(ctx context.Context, logger *slog.Logger) error {
	listener, err := agent.ListenVSock(guestapi.AgentPort)
	if err != nil {
		return fmt.Errorf("listen for guest agent connections: %w", err)
	}

	config := agent.DefaultConfig()

	config.Logger = logger
	if os.Getpid() == 1 {
		config.Workload = workload.New("/sysroot", workload.NewChildren(ctx, true))
		config.PowerOff = boot.Stop
	}

	err = agent.New(config).Serve(ctx, listener)
	if err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("serve guest agent: %w", err)
	}

	return nil
}
