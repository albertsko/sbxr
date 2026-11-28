// Package registry runs the test-owned OCI registry.
package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"time"

	gcrregistry "github.com/google/go-containerregistry/pkg/registry"
)

const shutdownTimeout = 10 * time.Second

// Server is an OCI registry serving an in-memory image store.
type Server struct {
	server  *http.Server
	stopped chan error
}

// Start serves an in-memory OCI registry on listener.
func Start(listener net.Listener) *Server {
	handler := gcrregistry.New(gcrregistry.Logger(log.New(io.Discard, "", 0)))
	httpServer := &http.Server{
		Addr:                         "",
		Handler:                      handler,
		DisableGeneralOptionsHandler: false,
		TLSConfig:                    nil,
		ReadTimeout:                  30 * time.Second,
		ReadHeaderTimeout:            10 * time.Second,
		WriteTimeout:                 30 * time.Second,
		IdleTimeout:                  30 * time.Second,
		MaxHeaderBytes:               0,
		MaxHeaderValueCount:          0,
		TLSNextProto:                 nil,
		ConnState:                    nil,
		ErrorLog:                     nil,
		BaseContext:                  nil,
		ConnContext:                  nil,
		HTTP2:                        nil,
		Protocols:                    nil,
		DisableClientPriority:        false,
	}

	server := &Server{
		server:  httpServer,
		stopped: make(chan error, 1),
	}
	go func() {
		server.stopped <- httpServer.Serve(listener)
	}()

	return server
}

// Close gracefully stops the registry.
func (s *Server) Close(ctx context.Context) error {
	shutdownCtx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()

	var shutdownErr error
	if err := s.server.Shutdown(shutdownCtx); err != nil {
		shutdownErr = fmt.Errorf("shut down registry HTTP server: %w", err)
	}

	select {
	case err := <-s.stopped:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			shutdownErr = errors.Join(shutdownErr, fmt.Errorf("serve registry: %w", err))
		}
	case <-shutdownCtx.Done():
		shutdownErr = errors.Join(shutdownErr, fmt.Errorf("wait for registry: %w", shutdownCtx.Err()))
	}

	return shutdownErr
}
