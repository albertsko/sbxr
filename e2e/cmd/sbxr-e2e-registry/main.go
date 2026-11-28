package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/albertsko/sbxr/e2e/internal/registry"
)

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "sbxr-e2e-registry: %v\n", err)

		os.Exit(1)
	}
}

func run() error {
	listenAddress := flag.String("listen", "", "non-loopback listen address")

	flag.Parse()

	if *listenAddress == "" {
		return errors.New("-listen is required")
	}

	listenConfig := net.ListenConfig{}

	listener, err := listenConfig.Listen(context.Background(), "tcp", *listenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *listenAddress, err)
	}

	server := registry.Start(listener)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	<-ctx.Done()

	if err := server.Close(context.Background()); err != nil {
		return fmt.Errorf("close registry: %w", err)
	}

	return nil
}
