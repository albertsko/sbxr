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
	"time"

	"github.com/albertsko/sbxr/internal/guest/agent"
	"github.com/albertsko/sbxr/internal/guest/boot"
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
	trustRetryStart  = 100 * time.Millisecond
	trustRetryMax    = 5 * time.Second
)

func main() {
	if os.Getpid() == 1 {
		if err := boot.Init(); err != nil {
			fmt.Fprintln(os.Stderr, "guest init:", err)
		}

		boot.Stop()
	}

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

	retryTrust := false

	snapshot, snapshotErr := host.TrustSnapshot(ctx)
	if snapshotErr != nil {
		hasSnapshot := manager.HasSnapshot()

		logTrustFetchFailure(ctx, logger, snapshotErr, hasSnapshot)

		retryTrust = !hasSnapshot
	} else {
		err := applyTrustSnapshot(ctx, manager, snapshot)
		if errors.Is(err, trust.ErrStaleSnapshot) {
			hasSnapshot := manager.HasSnapshot()
			if hasSnapshot {
				logger.WarnContext(ctx, "ignored public trust snapshot older than active guest trust")
			} else {
				logger.WarnContext(
					ctx,
					"public trust snapshot is older than durable guest state; container creation remains fail closed",
				)
			}

			retryTrust = !hasSnapshot
		} else if err != nil {
			return fmt.Errorf("publish initial container trust: %w", err)
		}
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

	results := make(chan error, 3)
	resultCount := 2

	go func() {
		results <- proxy.Serve(serveCtx, unixListener, vsockListener)
	}()
	go func() {
		results <- serveTrustControl(serveCtx, trustListener, manager)
	}()

	if retryTrust {
		resultCount++

		go func() {
			err := retryTrustSnapshot(serveCtx, logger, host, manager)
			if err == nil {
				<-serveCtx.Done()
				err = serveCtx.Err()
			}

			results <- err
		}()
	}

	resultErr := serveError(<-results)

	cancel()

	for range resultCount - 1 {
		resultErr = errors.Join(resultErr, serveError(<-results))
	}

	if resultErr != nil {
		return fmt.Errorf("serve Docker API proxy: %w", resultErr)
	}

	return nil
}

func retryTrustSnapshot(
	ctx context.Context,
	logger *slog.Logger,
	host *hostclient.Client,
	manager *trust.Manager,
) error {
	backoff := trustRetryStart

	for {
		if manager.HasSnapshot() {
			return nil
		}

		timer := time.NewTimer(backoff)

		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}

			return fmt.Errorf("wait to retry public trust snapshot: %w", ctx.Err())
		case <-timer.C:
		}

		snapshot, err := host.TrustSnapshot(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("fetch retried public trust snapshot: %w", ctx.Err())
			}

			logTrustFetchFailure(ctx, logger, err, manager.HasSnapshot())

			backoff = min(backoff*2, trustRetryMax)

			continue
		}

		err = applyTrustSnapshot(ctx, manager, snapshot)
		if err == nil {
			return nil
		}

		if errors.Is(err, trust.ErrStaleSnapshot) {
			if manager.HasSnapshot() {
				return nil
			}

			logger.WarnContext(
				ctx,
				"public trust snapshot is older than guest state; container creation remains fail closed",
			)

			backoff = min(backoff*2, trustRetryMax)

			continue
		}

		return fmt.Errorf("publish recovered container trust: %w", err)
	}
}

func applyTrustSnapshot(
	ctx context.Context,
	manager *trust.Manager,
	snapshot guestapi.TrustSnapshot,
) error {
	_, err := manager.Update(ctx, trust.Snapshot{
		Generation: snapshot.Generation,
		CAPEM:      snapshot.CAPEM,
		Inject:     snapshot.Inject,
	})
	if err != nil {
		return fmt.Errorf("update container trust: %w", err)
	}

	return nil
}

func logTrustFetchFailure(
	ctx context.Context,
	logger *slog.Logger,
	err error,
	hasSnapshot bool,
) {
	if remote, ok := errors.AsType[*hostclient.RemoteError](err); ok {
		if remote.Code == "unavailable" {
			if hasSnapshot {
				logger.WarnContext(ctx, "public trust snapshot is unavailable; retaining active guest trust")

				return
			}

			logger.WarnContext(ctx, "public trust snapshot is unavailable; container creation remains fail closed")

			return
		}

		if hasSnapshot {
			logger.WarnContext(
				ctx,
				"physical-host trust service rejected the snapshot request; retaining active guest trust",
			)

			return
		}

		logger.WarnContext(
			ctx,
			"physical-host trust service rejected the snapshot request; container creation remains fail closed",
		)

		return
	}

	if hasSnapshot {
		logger.WarnContext(ctx, "physical-host trust service is unreachable; retaining active guest trust")

		return
	}

	logger.WarnContext(ctx, "physical-host trust service is unreachable; container creation remains fail closed")
}

func serveError(err error) error {
	if errors.Is(err, context.Canceled) {
		return nil
	}

	return err
}
