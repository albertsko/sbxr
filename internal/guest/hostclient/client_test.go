package hostclient_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/hostclient"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	testRequestID   = "request-1"
	testContainerID = "container-1"
)

func TestClientPortLifecycleReconnects(t *testing.T) {
	t.Parallel()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	requests := make(chan guestapi.Request, 5)
	serverDone := make(chan error, 1)

	go serveCalls(listener, requests, serverDone, 5)

	var dials atomic.Int64

	client := hostclient.New(hostclient.Options{
		Dial: func(ctx context.Context) (net.Conn, error) {
			dials.Add(1)

			return (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
		},
		CallTimeout: time.Second,
	})

	admitted, err := client.Admit(t.Context(), guestapi.PortsAdmitRequest{
		RequestID: testRequestID,
		Ports: []guestapi.PortRequest{{
			Protocol:          guestapi.PortProtocolTCP,
			ContainerPort:     80,
			RequestedHostPort: 0,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(admitted.Ports) != 1 || admitted.Ports[0].HostPort != 49152 {
		t.Fatalf("unexpected admitted ports: %#v", admitted.Ports)
	}

	if err := client.Commit(t.Context(), guestapi.PortsCommitRequest{
		RequestID:   testRequestID,
		ContainerID: testContainerID,
	}); err != nil {
		t.Fatal(err)
	}

	if err := client.Release(t.Context(), guestapi.PortsReleaseRequest{
		ContainerID: testContainerID,
	}); err != nil {
		t.Fatal(err)
	}

	if err := client.Abort(t.Context(), guestapi.PortsAbortRequest{
		RequestID: "request-2",
	}); err != nil {
		t.Fatal(err)
	}

	if err := client.Reconcile(t.Context(), guestapi.PortsReconcileRequest{
		ContainerIDs: []string{testContainerID},
	}); err != nil {
		t.Fatal(err)
	}

	if got := dials.Load(); got != 5 {
		t.Fatalf("dial count = %d, want 5", got)
	}

	wantMethods := []guestapi.Method{
		guestapi.MethodPortsAdmit,
		guestapi.MethodPortsCommit,
		guestapi.MethodPortsRelease,
		guestapi.MethodPortsAbort,
		guestapi.MethodPortsReconcile,
	}
	for index, want := range wantMethods {
		request := <-requests
		if request.Method != want {
			t.Errorf("request %d method = %q, want %q", index, request.Method, want)
		}
	}

	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func TestClientReturnsRemoteError(t *testing.T) {
	t.Parallel()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	serverDone := make(chan error, 1)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverDone <- err

			return
		}
		defer func() { _ = conn.Close() }()

		var request guestapi.Request
		if err := guestapi.ReadFrame(conn, &request); err != nil {
			serverDone <- err

			return
		}

		serverDone <- guestapi.WriteFrame(conn, guestapi.Response{
			ID: request.ID,
			Error: &guestapi.ResponseError{
				Code:    "policy_denied",
				Message: "port 80 is denied",
			},
		})
	}()

	client := newTCPClient(listener, time.Second)
	_, err = client.Admit(t.Context(), guestapi.PortsAdmitRequest{RequestID: testRequestID})

	remoteErr, ok := errors.AsType[*hostclient.RemoteError](err)
	if !ok {
		t.Fatalf("Admit error = %v, want *hostclient.RemoteError", err)
	}

	if remoteErr.Code != "policy_denied" || remoteErr.Message != "port 80 is denied" {
		t.Fatalf("unexpected remote error: %#v", remoteErr)
	}

	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func TestClientCallTimeout(t *testing.T) {
	t.Parallel()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	serverDone := make(chan error, 1)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverDone <- err

			return
		}
		defer func() { _ = conn.Close() }()

		var request guestapi.Request
		if err := guestapi.ReadFrame(conn, &request); err != nil {
			serverDone <- err

			return
		}

		_, err = io.Copy(io.Discard, conn)
		serverDone <- err
	}()

	client := newTCPClient(listener, 25*time.Millisecond)

	_, err = client.Admit(t.Context(), guestapi.PortsAdmitRequest{RequestID: testRequestID})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Admit error = %v, want context deadline exceeded", err)
	}

	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func serveCalls(
	listener net.Listener,
	requests chan<- guestapi.Request,
	done chan<- error,
	count int,
) {
	for range count {
		conn, err := listener.Accept()
		if err != nil {
			done <- err

			return
		}

		var request guestapi.Request
		if err := guestapi.ReadFrame(conn, &request); err != nil {
			_ = conn.Close()

			done <- err

			return
		}

		requests <- request

		result, err := responseFor(request)
		if err != nil {
			_ = conn.Close()

			done <- err

			return
		}

		if err := guestapi.WriteFrame(conn, guestapi.Response{
			ID:     request.ID,
			Result: result,
		}); err != nil {
			_ = conn.Close()

			done <- err

			return
		}

		if err := conn.Close(); err != nil {
			done <- err

			return
		}
	}

	done <- nil
}

func responseFor(request guestapi.Request) (jsontext.Value, error) {
	var result any

	switch request.Method {
	case guestapi.MethodPortsAdmit:
		result = guestapi.PortsAdmitResponse{
			Ports: []guestapi.AdmittedPort{{
				Protocol:      guestapi.PortProtocolTCP,
				ContainerPort: 80,
				HostPort:      49152,
			}},
		}
	case guestapi.MethodPortsCommit:
		result = guestapi.PortsCommitResponse{}
	case guestapi.MethodPortsAbort:
		result = guestapi.PortsAbortResponse{}
	case guestapi.MethodPortsRelease:
		result = guestapi.PortsReleaseResponse{}
	case guestapi.MethodPortsReconcile:
		result = guestapi.PortsReconcileResponse{}
	case guestapi.MethodPing,
		guestapi.MethodInfo,
		guestapi.MethodShutdown,
		guestapi.MethodTrustSnapshot,
		guestapi.MethodTrustUpdate,
		guestapi.MethodTrustReport:
		return nil, errors.New("unexpected agent method")
	default:
		return nil, errors.New("unexpected method")
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("marshal response: %w", err)
	}

	return jsontext.Value(encoded), nil
}

func newTCPClient(listener net.Listener, timeout time.Duration) *hostclient.Client {
	return hostclient.New(hostclient.Options{
		Dial: func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
		},
		CallTimeout: timeout,
	})
}
