package guestclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestCancelRetriesFailedControlConnection(t *testing.T) {
	t.Parallel()

	testCancelRetry(t, guestapi.MethodDockerCancel, func(client *Client) error {
		session := &DockerSession{Conn: nil, client: client, id: "0123456789abcdef0123456789abcdef"}
		return CancelWithRetry(t.Context(), session.Cancel)
	})
}

func TestExecCancelRetriesFailedControlConnection(t *testing.T) {
	t.Parallel()
	testCancelRetry(t, guestapi.MethodExecCancel, func(client *Client) error {
		session := &ExecSession{Conn: nil, client: client, id: "0123456789abcdef0123456789abcdef"}
		return session.Cancel(t.Context())
	})
}

func testCancelRetry(t *testing.T, expectedMethod guestapi.Method, send func(*Client) error) {
	t.Helper()
	//nolint:usetesting // macOS Unix sockets require a short path.
	dir, err := os.MkdirTemp("/tmp", "cancel-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	socket := filepath.Join(dir, "agent.sock")

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	backend, peer := net.Pipe()
	writeDone := make(chan error, 1)

	go func() { _, err := backend.Write([]byte("blocked backend output")); writeDone <- err }()

	serverDone := make(chan error, 1)
	go func() { defer close(serverDone); serverDone <- serveCancelAfterFailure(listener, peer, expectedMethod) }()

	t.Cleanup(func() { _ = listener.Close(); _ = backend.Close(); _ = peer.Close(); <-serverDone })

	select {
	case err := <-writeDone:
		t.Fatalf("backend was not blocked: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	if err := send(New(socket)); err != nil {
		t.Fatalf("cancel did not reach guest after failed first connection: %v", err)
	}

	select {
	case <-writeDone:
	case <-time.After(time.Second):
		t.Fatal("guest backend remained blocked")
	}

	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func serveCancelAfterFailure(listener net.Listener, backend net.Conn, expectedMethod guestapi.Method) error {
	first, err := listener.Accept()
	if err != nil {
		return fmt.Errorf("serve cancellation: %w", err)
	}

	_ = first.Close() // Drop the first control connection before acknowledging cancellation.

	second, err := listener.Accept()
	if err != nil {
		return fmt.Errorf("serve cancellation: %w", err)
	}
	defer second.Close()

	_ = second.SetDeadline(time.Now().Add(time.Second))

	var hello guestapi.Hello
	if err := guestapi.ReadFrame(second, &hello); err != nil {
		return fmt.Errorf("serve cancellation: %w", err)
	}

	if hello.Stream != guestapi.StreamControl {
		return fmt.Errorf("stream = %q", hello.Stream)
	}

	var request guestapi.Request
	if err := guestapi.ReadFrame(second, &request); err != nil {
		return fmt.Errorf("serve cancellation: %w", err)
	}

	if request.Method != expectedMethod {
		return fmt.Errorf("method = %q", request.Method)
	}

	_ = backend.Close()

	if err := guestapi.WriteFrame(
		second,
		guestapi.Response{ID: request.ID, Result: []byte("{}"), Error: nil},
	); err != nil {
		return fmt.Errorf("acknowledge cancellation: %w", err)
	}

	return nil
}

func TestCancelRetryBound(t *testing.T) {
	t.Parallel()

	attempts := 0

	err := CancelWithRetry(t.Context(), func(context.Context) error { attempts++; return io.EOF })
	if attempts != 3 || !errors.Is(err, io.EOF) {
		t.Fatalf("attempts=%d, error=%v", attempts, err)
	}
}

func TestCancelStopsAtParentDeadline(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()

	attempts := 0

	err := CancelWithRetry(ctx, func(ctx context.Context) error { attempts++; <-ctx.Done(); return ctx.Err() })
	if attempts != 1 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("attempts=%d, error=%v", attempts, err)
	}
}

func TestCancelDoesNotRetryRemoteFailure(t *testing.T) {
	t.Parallel()

	failure := errors.New("remote rejection")
	attempts := 0

	err := CancelWithRetry(t.Context(), func(context.Context) error { attempts++; return failure })
	if attempts != 1 || !errors.Is(err, failure) {
		t.Fatalf("attempts=%d, error=%v", attempts, err)
	}
}
