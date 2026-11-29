package hostapi

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/albertsko/sbxr/internal/host/network/publish"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	defaultMaxConnections  = 32
	defaultMaxRequests     = 64
	defaultIOTimeout       = 30 * time.Second
	maxPortsPerAdmission   = 128
	maxReconcileContainers = 4096
	maxIdentifierBytes     = 128

	errorCodeInternal = "internal"
	logKeyError       = "error"
)

// Options configures a Server.
type Options struct {
	SocketPath               string
	Publisher                Publisher
	TrustSnapshot            func(context.Context) (guestapi.TrustSnapshot, error)
	Logger                   *slog.Logger
	MaxConnections           int
	MaxRequestsPerConnection int
	IOTimeout                time.Duration
}

// Publisher is the port-admission surface used by the guest host API.
type Publisher interface {
	Admit(context.Context, string, []guestapi.PortRequest) ([]guestapi.AdmittedPort, error)
	Commit(string, string) error
	Abort(string)
	Release(string)
	Reconcile([]string)
}

// Server owns one host.sock listener.
type Server struct {
	socketPath     string
	publisher      Publisher
	trustSnapshot  func(context.Context) (guestapi.TrustSnapshot, error)
	logger         *slog.Logger
	listener       net.Listener
	maxConnections int
	maxRequests    int
	ioTimeout      time.Duration

	mu          sync.Mutex
	connections map[net.Conn]struct{}
	serving     bool
	closed      bool
	wg          sync.WaitGroup
	closeOnce   sync.Once
	closeErr    error
}

// New binds a host API unix socket before the host VM can connect.
func New(opts Options) (*Server, error) {
	if opts.SocketPath == "" {
		return nil, errors.New("host API socket path is required")
	}

	if opts.Publisher == nil {
		return nil, errors.New("host API publisher is required")
	}

	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}

	if opts.TrustSnapshot == nil {
		opts.TrustSnapshot = func(context.Context) (guestapi.TrustSnapshot, error) {
			return guestapi.TrustSnapshot{}, errors.New("public trust snapshot is unavailable")
		}
	}

	if opts.MaxConnections <= 0 {
		opts.MaxConnections = defaultMaxConnections
	}

	if opts.MaxRequestsPerConnection <= 0 {
		opts.MaxRequestsPerConnection = defaultMaxRequests
	}

	if opts.IOTimeout <= 0 {
		opts.IOTimeout = defaultIOTimeout
	}

	if err := removeStaleSocket(opts.SocketPath); err != nil {
		return nil, err
	}

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(context.Background(), "unix", opts.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("listen on host API socket %s: %w", opts.SocketPath, err)
	}

	if err := os.Chmod(opts.SocketPath, 0o600); err != nil {
		_ = listener.Close()
		_ = os.Remove(opts.SocketPath)

		return nil, fmt.Errorf("set host API socket permissions: %w", err)
	}

	return &Server{
		socketPath:     opts.SocketPath,
		publisher:      opts.Publisher,
		trustSnapshot:  opts.TrustSnapshot,
		logger:         opts.Logger,
		listener:       listener,
		maxConnections: opts.MaxConnections,
		maxRequests:    opts.MaxRequestsPerConnection,
		ioTimeout:      opts.IOTimeout,
		mu:             sync.Mutex{},
		connections:    make(map[net.Conn]struct{}),
		serving:        false,
		closed:         false,
		wg:             sync.WaitGroup{},
		closeOnce:      sync.Once{},
		closeErr:       nil,
	}, nil
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect host API socket %s: %w", path, err)
	}

	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("host API socket path %s exists and is not a socket", path)
	}

	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale host API socket %s: %w", path, err)
	}

	return nil
}

// Serve accepts bounded guest API connections until ctx is canceled or Close is called.
func (s *Server) Serve(ctx context.Context) error {
	if ctx == nil {
		return errors.New("context is required")
	}

	s.mu.Lock()
	if s.serving {
		s.mu.Unlock()
		return errors.New("host API server is already serving")
	}

	if s.closed {
		s.mu.Unlock()
		return net.ErrClosed
	}

	s.serving = true
	s.mu.Unlock()

	stopClose := context.AfterFunc(ctx, func() {
		_ = s.Close()
	})
	defer stopClose()
	defer func() {
		_ = s.Close()
	}()

	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if ctx.Err() != nil || s.isClosed() || errors.Is(err, net.ErrClosed) {
				return nil
			}

			return fmt.Errorf("accept host API connection: %w", err)
		}

		if !s.register(conn) {
			_ = conn.Close()
			continue
		}

		go s.handleConnection(ctx, conn)
	}
}

func (s *Server) register(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed || len(s.connections) >= s.maxConnections {
		return false
	}

	s.connections[conn] = struct{}{}
	s.wg.Add(1)

	return true
}

func (s *Server) handleConnection(ctx context.Context, conn net.Conn) {
	defer func() {
		_ = conn.Close()

		s.mu.Lock()
		delete(s.connections, conn)
		s.mu.Unlock()

		s.wg.Done()
	}()

	for range s.maxRequests {
		if err := conn.SetReadDeadline(time.Now().Add(s.ioTimeout)); err != nil {
			return
		}

		var request guestapi.Request
		if err := guestapi.ReadFrame(conn, &request); err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				s.logger.Debug("reject guest API frame", logKeyError, err)
			}

			return
		}

		response := s.dispatch(ctx, request)
		if err := conn.SetWriteDeadline(time.Now().Add(s.ioTimeout)); err != nil {
			return
		}

		if err := guestapi.WriteFrame(conn, response); err != nil {
			return
		}
	}
}

func (s *Server) dispatch(ctx context.Context, request guestapi.Request) guestapi.Response {
	if request.ID == 0 {
		return errorResponse(request.ID, publish.ErrorInvalid, "request ID must be nonzero")
	}

	result, err := s.call(ctx, request.Method, request.Params)
	if err != nil {
		return errorResponse(request.ID, publish.CodeOf(err), err.Error())
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		return errorResponse(request.ID, errorCodeInternal, "encode host API response")
	}

	return guestapi.Response{
		ID:     request.ID,
		Result: jsontext.Value(encoded),
		Error:  nil,
	}
}

func (s *Server) call(
	ctx context.Context,
	method guestapi.Method,
	params jsontext.Value,
) (any, error) {
	switch method {
	case guestapi.MethodPortsAdmit:
		return s.admit(ctx, params)
	case guestapi.MethodPortsCommit:
		var request guestapi.PortsCommitRequest
		if err := decodeParams(params, &request); err != nil {
			return nil, err
		}

		if err := validateIdentifier("request ID", request.RequestID); err != nil {
			return nil, err
		}

		if err := validateIdentifier("container ID", request.ContainerID); err != nil {
			return nil, err
		}

		if err := s.publisher.Commit(request.RequestID, request.ContainerID); err != nil {
			return nil, relayPublisherError(err)
		}

		return guestapi.PortsCommitResponse{}, nil
	case guestapi.MethodPortsAbort:
		var request guestapi.PortsAbortRequest
		if err := decodeParams(params, &request); err != nil {
			return nil, err
		}

		if err := validateIdentifier("request ID", request.RequestID); err != nil {
			return nil, err
		}

		s.publisher.Abort(request.RequestID)

		return guestapi.PortsAbortResponse{}, nil
	case guestapi.MethodPortsRelease:
		var request guestapi.PortsReleaseRequest
		if err := decodeParams(params, &request); err != nil {
			return nil, err
		}

		if err := validateIdentifier("container ID", request.ContainerID); err != nil {
			return nil, err
		}

		s.publisher.Release(request.ContainerID)

		return guestapi.PortsReleaseResponse{}, nil
	case guestapi.MethodPortsReconcile:
		if err := s.reconcile(params); err != nil {
			return nil, err
		}

		return guestapi.PortsReconcileResponse{}, nil
	case guestapi.MethodTrustSnapshot:
		var request guestapi.TrustSnapshotRequest
		if err := decodeParams(params, &request); err != nil {
			return nil, err
		}

		snapshot, err := s.trustSnapshot(ctx)
		if err != nil {
			return nil, &publish.AdmissionError{
				Code: publish.ErrorClosed,
				Text: "public trust snapshot is unavailable",
				Err:  nil,
			}
		}

		return snapshot, nil
	case guestapi.MethodPing,
		guestapi.MethodInfo,
		guestapi.MethodShutdown,
		guestapi.MethodTrustUpdate,
		guestapi.MethodTrustReport:
		return nil, invalidRequest("method %q is unsupported", method)
	default:
		return nil, invalidRequest("method %q is unsupported", method)
	}
}

func (s *Server) admit(ctx context.Context, params jsontext.Value) (guestapi.PortsAdmitResponse, error) {
	var request guestapi.PortsAdmitRequest
	if err := decodeParams(params, &request); err != nil {
		return guestapi.PortsAdmitResponse{}, err
	}

	if err := validateIdentifier("request ID", request.RequestID); err != nil {
		return guestapi.PortsAdmitResponse{}, err
	}

	if len(request.Ports) == 0 || len(request.Ports) > maxPortsPerAdmission {
		return guestapi.PortsAdmitResponse{}, invalidRequest(
			"port admission count %d is outside 1-%d",
			len(request.Ports),
			maxPortsPerAdmission,
		)
	}

	ports, err := s.publisher.Admit(ctx, request.RequestID, request.Ports)
	if err != nil {
		return guestapi.PortsAdmitResponse{}, relayPublisherError(err)
	}

	return guestapi.PortsAdmitResponse{Ports: ports}, nil
}

func (s *Server) reconcile(params jsontext.Value) error {
	var request guestapi.PortsReconcileRequest
	if err := decodeParams(params, &request); err != nil {
		return err
	}

	if len(request.ContainerIDs) > maxReconcileContainers {
		return invalidRequest(
			"container reconciliation count %d exceeds %d",
			len(request.ContainerIDs),
			maxReconcileContainers,
		)
	}

	for _, containerID := range request.ContainerIDs {
		if err := validateIdentifier("container ID", containerID); err != nil {
			return err
		}
	}

	s.publisher.Reconcile(request.ContainerIDs)

	return nil
}

func relayPublisherError(err error) error {
	return &publish.AdmissionError{
		Code: publish.CodeOf(err),
		Text: err.Error(),
		Err:  err,
	}
}

func decodeParams(params jsontext.Value, destination any) error {
	if err := json.Unmarshal(params, destination, json.RejectUnknownMembers(true)); err != nil {
		return invalidRequest("decode request parameters: %v", err)
	}

	return nil
}

func validateIdentifier(name, value string) error {
	if value == "" {
		return invalidRequest("%s is required", name)
	}

	if len(value) > maxIdentifierBytes {
		return invalidRequest("%s exceeds %d bytes", name, maxIdentifierBytes)
	}

	if !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return invalidRequest("%s contains invalid text", name)
	}

	for _, character := range value {
		if unicode.IsControl(character) {
			return invalidRequest("%s contains a control character", name)
		}
	}

	return nil
}

func invalidRequest(format string, args ...any) error {
	return &publish.AdmissionError{
		Code: publish.ErrorInvalid,
		Text: "driver failed programming external connectivity: " + fmt.Sprintf(format, args...),
		Err:  nil,
	}
}

func errorResponse(id uint64, code publish.ErrorCode, message string) guestapi.Response {
	return guestapi.Response{
		ID:     id,
		Result: nil,
		Error: &guestapi.ResponseError{
			Code:    string(code),
			Message: message,
		},
	}
}

func (s *Server) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.closed
}

// Close stops accepting requests and waits for active handlers.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		listenerErr := s.listener.Close()
		if errors.Is(listenerErr, net.ErrClosed) {
			listenerErr = nil
		}

		s.mu.Lock()
		s.closed = true

		connections := make([]net.Conn, 0, len(s.connections))
		for conn := range s.connections {
			connections = append(connections, conn)
		}
		s.mu.Unlock()

		for _, conn := range connections {
			_ = conn.Close()
		}

		s.wg.Wait()

		removeErr := os.Remove(s.socketPath)
		if errors.Is(removeErr, os.ErrNotExist) {
			removeErr = nil
		}

		s.closeErr = errors.Join(listenerErr, removeErr)
	})

	return s.closeErr
}
