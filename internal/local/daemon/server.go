package daemon

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/unixpeer"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/logging"
	"github.com/albertsko/sbxr/internal/proto"
)

// ErrDetached requests a nonzero exit after daemon resources have been released.
var ErrDetached = errors.New("daemon detached")

// Run owns the daemon socket until graceful termination or replacement.
func Run(ctx context.Context, store vmstore.Store, version string, logger *slog.Logger) error {
	lock, err := lockDaemon(store.Run)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	listener, err := listenDaemon(ctx, store.Run)
	if err != nil {
		return err
	}

	defer func() { _ = listener.Close() }()

	s := newServer(store, version, logger)
	//nolint:exhaustruct_v5 // Private HTTP/1.1 server uses defaults outside header timeout.
	httpServer := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second}
	defer func() { _ = httpServer.Close() }()

	serving := make(chan error, 1)
	go func() { serving <- httpServer.Serve(daemonListener{listener}) }()

	autostartDone := make(chan struct{})

	go func() { s.autostart(); close(autostartDone) }()

	defer func() { s.closeAdmission(); <-autostartDone }()

	select {
	case <-ctx.Done():
		jobs := s.closeAdmission()
		_ = listener.Close()

		s.shutdown(jobs)

		return nil
	case <-s.detach:
		jobs := s.closeAdmission()
		_ = listener.Close()
		drained := make(chan struct{})

		go func() {
			for _, job := range jobs {
				<-job.done
			}

			s.responses.Wait()

			close(drained)
		}()

		select {
		case <-ctx.Done():
			s.shutdown(jobs)
			return nil
		case <-drained:
			if ctx.Err() != nil {
				s.shutdown(jobs)
				return nil
			}

			return ErrDetached
		}
	case err := <-serving:
		jobs := s.closeAdmission()
		s.shutdown(jobs)

		return fmt.Errorf("serve daemon: %w", err)
	}
}

func listenDaemon(ctx context.Context, root string) (net.Listener, error) {
	socket := filepath.Join(root, "daemon.sock")
	if err := paths.CheckSocketPath(socket); err != nil {
		return nil, fmt.Errorf("daemon socket: %w", err)
	}

	info, err := os.Lstat(socket)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect daemon socket: %w", err)
	}

	if err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("daemon path is not a socket")
		}

		probeCtx, cancel := context.WithTimeout(ctx, time.Second)
		conn, dialErr := (&net.Dialer{}).DialContext(probeCtx, "unix", socket)

		cancel()

		if dialErr == nil {
			_ = conn.Close()
			return nil, errors.New("live daemon socket already exists")
		}

		if !errors.Is(dialErr, syscall.ECONNREFUSED) && !errors.Is(dialErr, os.ErrNotExist) {
			return nil, fmt.Errorf("probe daemon socket: %w", dialErr)
		}

		if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("remove stale daemon socket: %w", err)
		}
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("bind daemon socket: %w", err)
	}

	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("protect daemon socket: %w", err)
	}

	return listener, nil
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Sbxr-Version", s.version)

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/status":
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/vms":
		entries, err := List(r.Context(), s.store)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, entries)
	case r.Method == http.MethodPost &&
		strings.HasPrefix(r.URL.Path, "/v1/vms/") && strings.HasSuffix(r.URL.Path, "/start"):
		name, _ := strings.CutPrefix(r.URL.Path, "/v1/vms/")

		name, ok := strings.CutSuffix(name, "/start")
		if !ok || name == "" {
			http.NotFound(w, r)
			return
		}

		if err := paths.ValidateVMName(name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		request, err := DecodeStart(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			http.Error(w, errClosing.Error(), http.StatusServiceUnavailable)

			return
		}

		s.responses.Add(1)

		s.mu.Unlock()
		defer s.responses.Done()

		controller := http.NewResponseController(w)
		_ = controller.SetWriteDeadline(time.Now().Add(startTimeout + 5*time.Second))
		status, err := s.start(r.Context(), name, request.Ports)

		result := StartResult{Status: status, Error: ""}
		if err != nil {
			result.Error = err.Error()
			s.logger.Error("VM start failed", slog.String(vmNameKey, name), logging.Err(err))
		}

		s.writeStartResult(w, result, startResponseCode(status, err))

	case r.Method == http.MethodPost && r.URL.Path == "/v1/detach":
		s.mu.Lock()
		if r.Header.Get("If-Match") != `"`+s.version+`"` || s.closed {
			s.mu.Unlock()
			http.Error(w, errVersionChanged.Error(), http.StatusPreconditionFailed)

			return
		}

		s.closeAdmissionLocked()
		s.mu.Unlock()

		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusAccepted)

		if err := http.NewResponseController(w).Flush(); err != nil {
			s.logger.Error("flush detach acknowledgment", logging.Err(err))
		}

		s.mu.Lock()
		select {
		case <-s.detach:
		default:
			close(s.detach)
		}
		s.mu.Unlock()
	default:
		http.NotFound(w, r)
	}
}

func (s *server) writeStartResult(w http.ResponseWriter, result StartResult, code int) {
	contentType := "application/json"

	data, encodeErr := json.Marshal(result)
	if encodeErr != nil {
		code = http.StatusInternalServerError
		contentType = "text/plain; charset=utf-8"
		data = []byte(encodeErr.Error() + "\n")
	}

	// Frame the whole response before marking it drained. net/http finishes chunks after handler return.
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(code)
	_, _ = w.Write(data)

	if err := http.NewResponseController(w).Flush(); err != nil {
		s.logger.Error("flush start result", logging.Err(err))
	}
}

type daemonListener struct{ net.Listener }

func (l daemonListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, fmt.Errorf("accept daemon: %w", err)
		}

		unixConn, ok := conn.(*net.UnixConn)
		if !ok {
			_ = conn.Close()
			return nil, errors.New("daemon connection is not a Unix socket")
		}

		peer, err := unixpeer.Credentials(unixConn)
		if err == nil && int64(peer.UID) == int64(os.Getuid()) {
			return conn, nil
		}

		_ = conn.Close()
	}
}

func startResponseCode(status proto.Status, err error) int {
	switch {
	case err == nil || status.State == "running":
		return http.StatusOK
	case errors.Is(err, errClosing):
		return http.StatusServiceUnavailable
	case errors.Is(err, vmstore.ErrBusy):
		return http.StatusConflict
	case errors.Is(err, vmstore.ErrNotFound):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}
