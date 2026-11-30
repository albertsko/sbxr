// Package agent serves the guest control plane and bulk streams.
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	defaultMaxConnections = 64
	handshakeTimeout      = 5 * time.Second
	logKeyError           = "err"
)

// Config contains plain guest-agent runtime options.
type Config struct {
	Logger          *slog.Logger
	MaxConnections  int
	BootIDPath      string
	DockerSocket    string
	TrustSocket     string
	Shell           string
	UnscopedShell   bool
	Systemctl       string
	InformationWait time.Duration
	TrustWait       time.Duration
}

// DefaultConfig returns the production guest-agent options.
func DefaultConfig() Config {
	return Config{
		Logger:          nil,
		MaxConnections:  defaultMaxConnections,
		BootIDPath:      "/proc/sys/kernel/random/boot_id",
		DockerSocket:    "/var/run/docker.sock",
		TrustSocket:     "/run/sbxr/trust-control.sock",
		Shell:           "/bin/bash",
		UnscopedShell:   false,
		Systemctl:       "/usr/bin/systemctl",
		InformationWait: 2 * time.Second,
		TrustWait:       30 * time.Second,
	}
}

// Server serves control calls and shell streams.
type Server struct {
	cacheDropActive atomic.Bool
	idleGate        agentGate
	epochs          *observerEpochs
	sequence        observationSequence
	units           unitWatcher
	controlKey      atomic.Pointer[[sha256.Size]byte]
	clock           clockState
	config          Config
	logger          *slog.Logger
	dockerClient    *dockerHTTPClient

	sessionsMu    sync.Mutex
	shellSequence uint64
	sessions      map[string]*shellSession
	sessionChange chan struct{}
}

type shellSession struct {
	ready chan struct{}
	pty   *ptyProcess
	err   error
}

// New returns a guest agent server.
func New(config Config) *Server {
	defaults := DefaultConfig()

	if config.Logger == nil {
		config.Logger = slog.New(slog.DiscardHandler)
	}

	if config.MaxConnections <= 0 {
		config.MaxConnections = defaults.MaxConnections
	}

	if config.BootIDPath == "" {
		config.BootIDPath = defaults.BootIDPath
	}

	if config.DockerSocket == "" {
		config.DockerSocket = defaults.DockerSocket
	}

	if config.TrustSocket == "" {
		config.TrustSocket = defaults.TrustSocket
	}

	if config.Shell == "" {
		config.Shell = defaults.Shell
	}

	if config.Systemctl == "" {
		config.Systemctl = defaults.Systemctl
	}

	if config.InformationWait <= 0 {
		config.InformationWait = defaults.InformationWait
	}

	if config.TrustWait <= 0 {
		config.TrustWait = defaults.TrustWait
	}

	return &Server{
		cacheDropActive: atomic.Bool{},
		idleGate:        agentGate{},
		epochs:          newObserverEpochs(filepath.Dir(config.TrustSocket)),
		sequence:        observationSequence{},
		units:           unitWatcher{},
		controlKey:      atomic.Pointer[[sha256.Size]byte]{},
		clock:           clockState{},
		config:          config,
		logger:          config.Logger,
		dockerClient:    newDockerHTTPClient(config.DockerSocket, config.InformationWait),
		sessionsMu:      sync.Mutex{},
		shellSequence:   0,
		sessions:        make(map[string]*shellSession),
		sessionChange:   make(chan struct{}),
	}
}

// Serve accepts connections until ctx ends or the listener fails.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	stopClose := context.AfterFunc(ctx, func() {
		_ = listener.Close()
	})
	defer stopClose()
	defer func() { _ = listener.Close() }()
	defer s.dockerClient.CloseIdleConnections()

	if listener.Addr().Network() == "vsock" {
		if _, err := s.epochs.allocate(observerSources{}); err != nil {
			// Clock and shell service do not require a usable idle proof.
			s.logger.WarnContext(ctx, "guest observer startup epoch unavailable", logKeyError, err)
		}

		watchCtx, cancel := context.WithCancel(ctx)

		var watchers sync.WaitGroup
		watchers.Go(func() { s.watchUnits(watchCtx) })

		defer func() {
			cancel()
			watchers.Wait()
		}()
	}

	slots := make(chan struct{}, s.config.MaxConnections)

	var connections sync.WaitGroup

	for {
		conn, err := listener.Accept()
		if err != nil {
			connections.Wait()

			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}

			return fmt.Errorf("accept guest agent connection: %w", err)
		}

		select {
		case slots <- struct{}{}:
			connections.Go(func() {
				defer func() { <-slots }()
				defer func() { _ = conn.Close() }()

				if err := s.serveConn(ctx, conn); err != nil {
					s.logger.DebugContext(ctx, "guest agent connection closed", logKeyError, err)
				}
			})
		default:
			_ = conn.Close()
		}
	}
}

func (s *Server) serveConn(ctx context.Context, conn net.Conn) error {
	stopClose := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	if err := conn.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return fmt.Errorf("set guestapi handshake deadline: %w", err)
	}

	var hello guestapi.Hello
	if err := guestapi.ReadFrame(conn, &hello); err != nil {
		return fmt.Errorf("read guestapi hello: %w", err)
	}

	if err := validateHello(hello); err != nil {
		return err
	}

	if err := conn.SetDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clear guestapi handshake deadline: %w", err)
	}

	switch hello.Stream {
	case guestapi.StreamControl:
		return s.serveControl(ctx, conn)
	case guestapi.StreamShell:
		return s.serveShell(ctx, conn, *hello.Shell)
	case guestapi.StreamShellResize:
		return s.serveShellResize(ctx, conn, hello.Shell.SessionID)
	default:
		return fmt.Errorf("unsupported guestapi stream %q", hello.Stream)
	}
}

func validateHello(hello guestapi.Hello) error {
	if hello.Version != guestapi.ProtocolVersion {
		return fmt.Errorf("guestapi version %d is not supported", hello.Version)
	}

	switch hello.Stream {
	case guestapi.StreamControl:
		if hello.Shell != nil {
			return errors.New("control hello contains shell setup")
		}
	case guestapi.StreamShell:
		if hello.Shell == nil {
			return errors.New("shell hello has no shell setup")
		}

		if hello.Shell.Rows == 0 || hello.Shell.Columns == 0 {
			return errors.New("shell hello has a zero terminal dimension")
		}

		if err := validateSessionID(hello.Shell.SessionID); err != nil {
			return err
		}
	case guestapi.StreamShellResize:
		if hello.Shell == nil {
			return errors.New("shell resize hello has no shell setup")
		}

		if hello.Shell.Rows != 0 || hello.Shell.Columns != 0 {
			return errors.New("shell resize hello contains a terminal size")
		}

		if err := validateSessionID(hello.Shell.SessionID); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown guestapi stream %q", hello.Stream)
	}

	return nil
}

func validateSessionID(id string) error {
	if len(id) != 32 {
		return fmt.Errorf("shell session ID has length %d, want 32", len(id))
	}

	if _, err := hex.DecodeString(id); err != nil {
		return fmt.Errorf("shell session ID is not hexadecimal: %w", err)
	}

	return nil
}

func encodeResult(value any) (jsontext.Value, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal guestapi result: %w", err)
	}

	return jsontext.Value(encoded), nil
}
