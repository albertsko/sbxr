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
	"github.com/albertsko/sbxr/internal/guest/dockerproxy"
	"github.com/albertsko/sbxr/internal/guest/hostclient"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	logKeyError      = "error"
	proxyCommand     = "proxy"
	dockerdCommand   = "dockerd"
	dockerSocketPath = "/var/run/docker.sock"
	dockerGroup      = "docker"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	if err := run(ctx, logger); err != nil {
		stop()
		logger.ErrorContext(ctx, "guest agent stopped", logKeyError, err)
		os.Exit(1)
	}

	stop()
}

func run(ctx context.Context, logger *slog.Logger) error {
	if len(os.Args) == 2 {
		switch os.Args[1] {
		case proxyCommand:
			return runProxy(ctx, logger)
		case dockerdCommand:
			return runDockerd()
		}
	}

	if len(os.Args) != 1 {
		return fmt.Errorf("usage: %s [%s|%s]", os.Args[0], proxyCommand, dockerdCommand)
	}

	return runAgent(ctx, logger)
}

func runAgent(ctx context.Context, logger *slog.Logger) error {
	listener, err := agent.ListenVSock(guestapi.AgentPort)
	if err != nil {
		return fmt.Errorf("listen for guest agent connections: %w", err)
	}

	config := agent.DefaultConfig()
	config.Logger = logger

	err = agent.New(config).Serve(ctx, listener)
	if err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("serve guest agent: %w", err)
	}

	return nil
}

func runProxy(ctx context.Context, logger *slog.Logger) error {
	host := hostclient.New(hostclient.Options{})

	proxy, err := dockerproxy.New(dockerproxy.Options{
		DockerSocket:  "",
		HostClient:    host,
		Logger:        logger,
		MaxCreateBody: 0,
	})
	if err != nil {
		return fmt.Errorf("configure Docker API proxy: %w", err)
	}

	unixListener, err := dockerproxy.ListenUnix(ctx, dockerSocketPath, dockerGroup)
	if err != nil {
		return fmt.Errorf("listen on Docker API proxy socket: %w", err)
	}
	defer func() { _ = unixListener.Close() }()

	vsockListener, err := agent.ListenVSock(guestapi.DockerPort)
	if err != nil {
		return fmt.Errorf("listen for Docker API vsock connections: %w", err)
	}
	defer func() { _ = vsockListener.Close() }()

	if err := proxy.Serve(ctx, unixListener, vsockListener); err != nil {
		return fmt.Errorf("serve Docker API proxy: %w", err)
	}

	return nil
}
