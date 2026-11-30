package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"

	networkstack "github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/logging"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// DockerEndpointOptions configures the daemon-owned physical Docker endpoint.
type DockerEndpointOptions struct {
	AcquireActivity func(string) func()
	Name            string
	SocketPath      string
	Dial            func(ctx context.Context) (net.Conn, error)
	Logger          *slog.Logger
}

// PublisherOptions configures one host VM's physical port publisher.
type PublisherOptions struct {
	AcquireActivity func(string) func()
	Name            string
	Stack           *networkstack.Stack
	Logger          *slog.Logger
}

// HostServerOptions configures the guest-to-host control socket.
type HostServerOptions struct {
	Name          string
	SocketPath    string
	Stack         *networkstack.Stack
	Publisher     Publisher
	TrustSnapshot func(context.Context) (guestapi.TrustSnapshot, error)
	Logger        *slog.Logger
}

// Publisher is the daemon-facing surface of a physical port publisher.
type Publisher interface {
	io.Closer
	Admit(context.Context, string, []guestapi.PortRequest) ([]guestapi.AdmittedPort, error)
	Commit(string, string) error
	Abort(string)
	Release(string)
	Reconcile([]string)
	Ports() []api.PublishedPort
	SetPolicy([]config.PortRange, []config.PortRange) error
}

// Hooks are integration points owned by the Docker endpoint and publish lanes.
type Hooks struct {
	StartDockerEndpoint func(context.Context, DockerEndpointOptions) (io.Closer, error)
	StartPublisher      func(context.Context, PublisherOptions) (Publisher, error)
	StartHostServer     func(context.Context, HostServerOptions) (io.Closer, error)
	CreateDockerContext func(context.Context, string, string) error
	RemoveDockerContext func(context.Context, string) error
}

func (hooks Hooks) withDefaults() Hooks {
	if hooks.StartDockerEndpoint == nil {
		hooks.StartDockerEndpoint = startPlaceholderDockerEndpoint
	}

	if hooks.StartPublisher == nil {
		hooks.StartPublisher = func(context.Context, PublisherOptions) (Publisher, error) {
			return emptyPublisher{}, nil
		}
	}

	if hooks.StartHostServer == nil {
		hooks.StartHostServer = startPlaceholderHostServer
	}

	if hooks.CreateDockerContext == nil {
		hooks.CreateDockerContext = func(context.Context, string, string) error {
			return nil
		}
	}

	if hooks.RemoveDockerContext == nil {
		hooks.RemoveDockerContext = func(context.Context, string) error {
			return nil
		}
	}

	return hooks
}

type emptyPublisher struct{}

func (emptyPublisher) Close() error {
	return nil
}

func (emptyPublisher) Ports() []api.PublishedPort {
	return []api.PublishedPort{}
}

func (emptyPublisher) Admit(
	context.Context,
	string,
	[]guestapi.PortRequest,
) ([]guestapi.AdmittedPort, error) {
	return nil, errors.New("port publisher is unavailable")
}

func (emptyPublisher) Commit(string, string) error {
	return errors.New("port publisher is unavailable")
}

func (emptyPublisher) Abort(string) {}

func (emptyPublisher) Release(string) {}

func (emptyPublisher) Reconcile([]string) {}

func (emptyPublisher) SetPolicy([]config.PortRange, []config.PortRange) error {
	return nil
}

type socketService struct {
	listener net.Listener
	done     chan struct{}
	close    sync.Once
}

func startPlaceholderDockerEndpoint(ctx context.Context, opts DockerEndpointOptions) (io.Closer, error) {
	return startSocketService(ctx, opts.SocketPath, opts.Logger)
}

func startPlaceholderHostServer(ctx context.Context, opts HostServerOptions) (io.Closer, error) {
	return startSocketService(ctx, opts.SocketPath, opts.Logger)
}

func startSocketService(ctx context.Context, path string, logger *slog.Logger) (*socketService, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale socket %s: %w", path, err)
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on placeholder socket %s: %w", path, err)
	}

	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("set placeholder socket mode: %w", err)
	}

	service := &socketService{
		listener: listener,
		done:     make(chan struct{}),
		close:    sync.Once{},
	}

	go func() {
		defer close(service.done)

		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			logger.DebugContext(ctx, "placeholder socket accepted a connection", slog.String(logging.KeyPath, path))

			_ = conn.Close()
		}
	}()

	return service, nil
}

func (service *socketService) Close() error {
	var err error

	service.close.Do(func() {
		err = service.listener.Close()
		<-service.done
	})

	if err != nil {
		return fmt.Errorf("close placeholder socket: %w", err)
	}

	return nil
}
