package guestclient_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/agent"
	"github.com/albertsko/sbxr/internal/host/guestclient"
)

func TestPingConcurrent(t *testing.T) {
	t.Parallel()

	client := startAgent(t, agent.DefaultConfig())

	var calls sync.WaitGroup
	for range 16 {
		calls.Go(func() {
			if err := client.Ping(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}

	calls.Wait()
}

func startAgent(t *testing.T, config agent.Config) *guestclient.Client {
	t.Helper()

	dir, err := shortSocketDir()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove test socket directory: %v", err)
		}
	})

	socketPath := filepath.Join(dir, "agent.sock")

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)
	go func() {
		done <- agent.New(config).Serve(ctx, listener)
	}()

	t.Cleanup(func() {
		cancel()

		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve guest agent: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("guest agent did not stop")
		}
	})

	return guestclient.New(socketPath)
}

func shortSocketDir() (string, error) {
	// t.TempDir includes the full test name, which can exceed the macOS unix-socket limit.
	dir, err := os.MkdirTemp("", "sbxr-agent-")
	if err != nil {
		return "", fmt.Errorf("create short socket directory: %w", err)
	}

	return dir, nil
}
