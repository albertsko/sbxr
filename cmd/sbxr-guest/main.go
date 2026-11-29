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
	"github.com/albertsko/sbxr/internal/guest/dockerproxy/trust"
	"github.com/albertsko/sbxr/internal/guest/hostclient"
	"github.com/albertsko/sbxr/internal/host/roots"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	logKeyError      = "error"
	proxyCommand     = "proxy"
	dockerdCommand   = "dockerd"
	dockerSocketPath = "/var/run/docker.sock"
	dockerGroup      = "docker"
	trustStateDir    = "/var/lib/sbxr/container-trust"
	trustControlPath = "/run/sbxr/trust-control.sock"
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

	imageSource := dockerproxy.NewImageSource("")
	defer imageSource.Close()

	manager, err := trust.New(trust.Options{
		StateDir:   trustStateDir,
		MozillaPEM: roots.PEM(),
		Inspect:    imageSource.Inspect,
		Roots:      imageSource.Roots,
	})
	if err != nil {
		return fmt.Errorf("configure container trust manager: %w", err)
	}
	defer func() { _ = manager.Close() }()

	proxyOptions := dockerproxy.Options{
		DockerSocket:  "",
		HostClient:    host,
		Logger:        logger,
		MaxCreateBody: 0,
	}

	snapshot, snapshotErr := host.TrustSnapshot(ctx)
	if snapshotErr == nil {
		if _, err := manager.Update(ctx, trust.Snapshot{
			Generation: snapshot.Generation,
			CAPEM:      snapshot.CAPEM,
			Inject:     snapshot.Inject,
		}); err != nil {
			return fmt.Errorf("publish initial container trust: %w", err)
		}
	} else if remote, ok := errors.AsType[*hostclient.RemoteError](snapshotErr); ok &&
		remote.Code == "unavailable" {
		logger.WarnContext(ctx, "public trust is unavailable; container creation remains fail closed")
	} else {
		return fmt.Errorf("fetch public trust snapshot: %w", snapshotErr)
	}

	proxy, err := dockerproxy.NewWithTrust(proxyOptions, manager)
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

	trustListener, err := listenTrustControl(ctx, trustControlPath)
	if err != nil {
		return err
	}
	defer func() { _ = trustListener.Close() }()

	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make(chan error, 2)
	go func() {
		results <- proxy.Serve(serveCtx, unixListener, vsockListener)
	}()
	go func() {
		results <- serveTrustControl(serveCtx, trustListener, manager)
	}()

	firstErr := <-results

	cancel()

	secondErr := <-results
	if err := errors.Join(serveError(firstErr), serveError(secondErr)); err != nil {
		return fmt.Errorf("serve Docker API proxy: %w", err)
	}

	return nil
}

func serveError(err error) error {
	if errors.Is(err, context.Canceled) {
		return nil
	}

	return err
}
