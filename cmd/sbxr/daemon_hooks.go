package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"github.com/albertsko/sbxr/internal/host/hostapi"
	"github.com/albertsko/sbxr/internal/host/network/publish"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/dockerapi"
	"github.com/albertsko/sbxr/internal/local/dockerctx"
	"github.com/albertsko/sbxr/internal/logging"
)

const logKeyService = "service"

type servingCloser interface {
	io.Closer
	Serve(context.Context) error
}

type runningService struct {
	service servingCloser
	done    chan struct{}

	mu       sync.Mutex
	serveErr error
}

type daemonPublisher struct {
	*publish.Publisher
}

func daemonHooks() daemon.Hooks {
	return daemon.Hooks{
		StartDockerEndpoint: startDockerEndpoint,
		StartPublisher:      startPublisher,
		StartHostServer:     startHostServer,
		CreateDockerContext: createDockerContext,
		RemoveDockerContext: removeDockerContext,
	}
}

func startDockerEndpoint(ctx context.Context, opts daemon.DockerEndpointOptions) (io.Closer, error) {
	endpoint, err := dockerapi.New(dockerapi.Options{
		AcquireActivity: opts.AcquireActivity,
		SocketPath:      opts.SocketPath,
		Dial:            opts.Dial,
		Logger:          opts.Logger,
	})
	if err != nil {
		return nil, fmt.Errorf("create Docker endpoint: %w", err)
	}

	return serveInBackground(ctx, endpoint, opts.Logger, "Docker endpoint"), nil
}

func startPublisher(
	_ context.Context,
	opts daemon.PublisherOptions,
) (daemon.Publisher, error) {
	return &daemonPublisher{Publisher: publish.New(publish.Options{
		AcquireActivity:  opts.AcquireActivity,
		Allow:            nil,
		Deny:             nil,
		DialGuest:        opts.Stack.DialGuest,
		Logger:           opts.Logger,
		AdmissionTimeout: 0,
		GuestDialTimeout: 0,
		UDPIdleTimeout:   0,
		MaxUDPSessions:   0,
	})}, nil
}

func startHostServer(ctx context.Context, opts daemon.HostServerOptions) (io.Closer, error) {
	server, err := hostapi.New(hostapi.Options{
		SocketPath:               opts.SocketPath,
		Publisher:                opts.Publisher,
		TrustSnapshot:            opts.TrustSnapshot,
		Logger:                   opts.Logger,
		MaxConnections:           0,
		MaxRequestsPerConnection: 0,
		IOTimeout:                0,
	})
	if err != nil {
		return nil, fmt.Errorf("create guest host API: %w", err)
	}

	return serveInBackground(ctx, server, opts.Logger, "guest host API"), nil
}

func createDockerContext(ctx context.Context, name, host string) error {
	if err := dockerctx.Create(ctx, dockerctx.Options{
		DockerConfigDir: "",
		Name:            "sbxr-" + name,
		Host:            host,
	}); err != nil {
		return fmt.Errorf("create Docker context: %w", err)
	}

	return nil
}

func removeDockerContext(ctx context.Context, name string) error {
	if err := dockerctx.Remove(ctx, dockerctx.Options{
		DockerConfigDir: "",
		Name:            "sbxr-" + name,
		Host:            "",
	}); err != nil {
		return fmt.Errorf("remove Docker context: %w", err)
	}

	return nil
}

func (publisher *daemonPublisher) SetPolicy(
	allowConfig, denyConfig []config.PortRange,
) error {
	allow, err := parsePortRanges(allowConfig)
	if err != nil {
		return fmt.Errorf("parse allowed port ranges: %w", err)
	}

	deny, err := parsePortRanges(denyConfig)
	if err != nil {
		return fmt.Errorf("parse denied port ranges: %w", err)
	}

	publisher.Publisher.SetPolicy(allow, deny)

	return nil
}

func parsePortRanges(configured []config.PortRange) ([]publish.PortRange, error) {
	ranges := make([]publish.PortRange, 0, len(configured))
	for _, configuredRange := range configured {
		portRange, err := publish.ParsePortRange(string(configuredRange))
		if err != nil {
			return nil, fmt.Errorf("parse port range %q: %w", configuredRange, err)
		}

		ranges = append(ranges, portRange)
	}

	return ranges, nil
}

func serveInBackground(
	ctx context.Context,
	service servingCloser,
	logger *slog.Logger,
	name string,
) *runningService {
	running := &runningService{
		service:  service,
		done:     make(chan struct{}),
		mu:       sync.Mutex{},
		serveErr: nil,
	}

	go func() {
		defer close(running.done)

		err := service.Serve(ctx)
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.ErrClosedPipe) {
			logger.ErrorContext(
				context.WithoutCancel(ctx),
				"daemon service stopped",
				slog.String(logKeyService, name),
				logging.Err(err),
			)
		}

		running.mu.Lock()
		running.serveErr = err
		running.mu.Unlock()
	}()

	return running
}

func (service *runningService) Close() error {
	closeErr := service.service.Close()
	<-service.done

	service.mu.Lock()
	serveErr := service.serveErr
	service.mu.Unlock()

	if errors.Is(serveErr, context.Canceled) {
		serveErr = nil
	}

	return errors.Join(closeErr, serveErr)
}
