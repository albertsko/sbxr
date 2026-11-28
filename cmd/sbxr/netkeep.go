package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/albertsko/sbxr/internal/host/fdkeeper"
)

func runNetkeep(args []string, stderr io.Writer) error {
	if len(args) != 2 {
		_, _ = fmt.Fprintln(stderr, "usage: sbxr __netkeep <socket-path> <inherited-fd>")
		return errUsage
	}

	fd, err := strconv.Atoi(args[1])
	if err != nil {
		return fmt.Errorf("parse inherited network descriptor: %w", err)
	}

	uid, err := currentUID()
	if err != nil {
		return err
	}

	server, err := fdkeeper.Listen(fdkeeper.Config{
		SocketPath: args[0],
		FD:         fd,
		OwnerUID:   uid,
	})
	if err != nil {
		return fmt.Errorf("start descriptor keeper: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := server.Serve(ctx); err != nil {
		return fmt.Errorf("serve descriptor keeper: %w", err)
	}

	return nil
}
