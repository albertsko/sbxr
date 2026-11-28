package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDockerReady(t *testing.T) {
	t.Parallel()

	dir, err := shortDockerSocketDir()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove test socket directory: %v", err)
		}
	})

	socketPath := filepath.Join(dir, "docker.sock")

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}

	server := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			if request.URL.Path != "/_ping" {
				http.NotFound(response, request)

				return
			}

			_, _ = response.Write([]byte("OK"))
		}),
	}

	done := make(chan error, 1)
	go func() {
		done <- server.Serve(listener)
	}()

	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			t.Errorf("shut down Docker test server: %v", err)
		}

		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve Docker test server: %v", err)
		}
	})

	config := DefaultConfig()

	config.DockerSocket = socketPath
	if !New(config).dockerReady(t.Context()) {
		t.Fatal("dockerReady = false, want true")
	}
}

func shortDockerSocketDir() (string, error) {
	// t.TempDir includes the full test name, which can exceed the macOS unix-socket limit.
	dir, err := os.MkdirTemp("", "sbxr-docker-")
	if err != nil {
		return "", fmt.Errorf("create short socket directory: %w", err)
	}

	return dir, nil
}
