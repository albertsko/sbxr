package hostapi_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/hostapi"
	"github.com/albertsko/sbxr/internal/host/network/publish"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	testContainerPort = 18080
	testTimeout       = 5 * time.Second
	testContainerID   = "container-a"
)

func TestPortsCallsUseRealUnixAndLoopbackListeners(t *testing.T) {
	t.Parallel()

	echo := startTCPEcho(t)
	publisher := newPublisher(t, echo.address())
	socketPath := shortSocketPath(t)
	server := startServer(t, hostapi.Options{
		SocketPath: socketPath,
		Publisher:  publisher,
	})

	info, err := os.Stat(socketPath)
	if err != nil {
		t.Fatal(err)
	}

	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("host API socket mode = %o, want 600", got)
	}

	admit := callHost[guestapi.PortsAdmitResponse](
		t,
		socketPath,
		guestapi.MethodPortsAdmit,
		guestapi.PortsAdmitRequest{
			RequestID: "request-a",
			Ports: []guestapi.PortRequest{{
				Protocol:          guestapi.PortProtocolTCP,
				ContainerPort:     testContainerPort,
				RequestedHostPort: 0,
			}},
		},
	)
	if len(admit.Ports) != 1 {
		t.Fatalf("Ports.Admit returned %d ports, want 1", len(admit.Ports))
	}

	callHost[guestapi.PortsCommitResponse](
		t,
		socketPath,
		guestapi.MethodPortsCommit,
		guestapi.PortsCommitRequest{
			RequestID:   "request-a",
			ContainerID: testContainerID,
		},
	)

	active := publisher.Active()
	if len(active) != 1 || active[0].ContainerID != testContainerID {
		t.Fatalf("Active() = %+v, want one binding for container-a", active)
	}

	assertTCPEcho(t, admit.Ports[0].HostPort, []byte("host-api-published-port"))

	callHost[guestapi.PortsReconcileResponse](
		t,
		socketPath,
		guestapi.MethodPortsReconcile,
		guestapi.PortsReconcileRequest{ContainerIDs: []string{testContainerID}},
	)

	if got := publisher.Active(); len(got) != 1 {
		t.Fatalf("Active() after retaining reconciliation = %+v, want one binding", got)
	}

	callHost[guestapi.PortsReconcileResponse](
		t,
		socketPath,
		guestapi.MethodPortsReconcile,
		guestapi.PortsReconcileRequest{ContainerIDs: []string{}},
	)
	assertTCPDialFails(t, admit.Ports[0].HostPort)

	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRejectsUntrustedRequests(t *testing.T) {
	t.Parallel()

	publisher := newPublisher(t, "")
	socketPath := shortSocketPath(t)
	startServer(t, hostapi.Options{
		SocketPath: socketPath,
		Publisher:  publisher,
	})

	tests := []struct {
		name   string
		method guestapi.Method
		params any
		text   string
	}{
		{
			name:   "unknown method",
			method: "Files.Read",
			params: struct{}{},
			text:   "unsupported",
		},
		{
			name:   "empty request ID",
			method: guestapi.MethodPortsAbort,
			params: guestapi.PortsAbortRequest{},
			text:   "request ID is required",
		},
		{
			name:   "long container ID",
			method: guestapi.MethodPortsRelease,
			params: guestapi.PortsReleaseRequest{ContainerID: strings.Repeat("x", 129)},
			text:   "exceeds 128 bytes",
		},
		{
			name:   "too many ports",
			method: guestapi.MethodPortsAdmit,
			params: guestapi.PortsAdmitRequest{
				RequestID: "too-many",
				Ports:     make([]guestapi.PortRequest, 129),
			},
			text: "outside 1-128",
		},
		{
			name:   "host port out of range",
			method: guestapi.MethodPortsAdmit,
			params: map[string]any{
				"request_id": "out-of-range",
				"ports": []map[string]any{{
					"protocol":            "tcp",
					"container_port":      80,
					"requested_host_port": 70000,
				}},
			},
			text: "70000",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			response := rawCall(t, socketPath, 1, tt.method, tt.params)
			if response.Error == nil {
				t.Fatal("host API call succeeded, want error")
			}

			if response.Error.Code != string(publish.ErrorInvalid) {
				t.Fatalf("error code = %q, want %q", response.Error.Code, publish.ErrorInvalid)
			}

			if !strings.Contains(response.Error.Message, tt.text) {
				t.Fatalf("error %q does not contain %q", response.Error.Message, tt.text)
			}
		})
	}
}

func TestBoundsFramesAndRequestsPerConnection(t *testing.T) {
	t.Parallel()

	publisher := newPublisher(t, "")
	socketPath := shortSocketPath(t)
	startServer(t, hostapi.Options{
		SocketPath:               socketPath,
		Publisher:                publisher,
		MaxRequestsPerConnection: 2,
		IOTimeout:                testTimeout,
	})

	oversized := dialHost(t, socketPath)

	var header [4]byte
	binary.BigEndian.PutUint32(header[:], guestapi.MaxFrameSize+1)

	if _, err := oversized.Write(header[:]); err != nil {
		t.Fatal(err)
	}

	if err := oversized.SetReadDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	var oneByte [1]byte
	if _, err := oversized.Read(oneByte[:]); err == nil {
		t.Fatal("oversized frame connection remained open")
	}

	_ = oversized.Close()

	conn := dialHost(t, socketPath)
	defer conn.Close()

	for id := uint64(1); id <= 2; id++ {
		writeRequest(t, conn, id, guestapi.MethodPortsAbort, guestapi.PortsAbortRequest{
			RequestID: fmt.Sprintf("request-%d", id),
		})

		var response guestapi.Response
		if err := guestapi.ReadFrame(conn, &response); err != nil {
			t.Fatal(err)
		}

		if response.Error != nil {
			t.Fatalf("request %d error = %+v", id, response.Error)
		}
	}

	encoded, err := json.Marshal(guestapi.PortsAbortRequest{
		RequestID: "request-3",
	})
	if err != nil {
		t.Fatal(err)
	}

	err = guestapi.WriteFrame(conn, guestapi.Request{
		ID:     3,
		Method: guestapi.MethodPortsAbort,
		Params: jsontext.Value(encoded),
	})
	if err == nil {
		if err := conn.SetReadDeadline(time.Now().Add(testTimeout)); err != nil {
			t.Fatal(err)
		}

		var response guestapi.Response
		if err := guestapi.ReadFrame(conn, &response); err == nil {
			t.Fatal("server accepted more than the per-connection request limit")
		}
	}
}

func TestNewRefusesNonSocketPath(t *testing.T) {
	t.Parallel()

	publisher := newPublisher(t, "")
	path := filepath.Join(t.TempDir(), guestapi.HostSocketName)

	if err := os.WriteFile(path, []byte("do not replace"), 0o600); err != nil {
		t.Fatal(err)
	}

	server, err := hostapi.New(hostapi.Options{
		SocketPath: path,
		Publisher:  publisher,
	})
	if err == nil {
		_ = server.Close()

		t.Fatal("New() replaced a non-socket path")
	}

	data, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}

	if string(data) != "do not replace" {
		t.Fatalf("path content = %q, want original content", data)
	}
}

func shortSocketPath(t *testing.T) string {
	t.Helper()

	base := filepath.Join(os.TempDir(), "opencode")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}

	directory, err := os.MkdirTemp(base, "h") //nolint:usetesting // t.TempDir paths exceed the macOS unix socket limit.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Error(err)
		}
	})

	return filepath.Join(directory, guestapi.HostSocketName)
}

func newPublisher(t *testing.T, tcpAddress string) *publish.Publisher {
	t.Helper()

	dialer := net.Dialer{}
	publisher := publish.New(publish.Options{
		DialGuest: func(ctx context.Context, network string, port uint16) (net.Conn, error) {
			if network != "tcp" || port != testContainerPort || tcpAddress == "" {
				return nil, fmt.Errorf("guest endpoint %s/%d is unavailable", network, port)
			}

			conn, err := dialer.DialContext(ctx, "tcp4", tcpAddress)
			if err != nil {
				return nil, fmt.Errorf("dial real guest endpoint: %w", err)
			}

			return conn, nil
		},
	})

	t.Cleanup(func() {
		if err := publisher.Close(); err != nil {
			t.Error(err)
		}
	})

	return publisher
}

func startServer(t *testing.T, options hostapi.Options) *hostapi.Server {
	t.Helper()

	server, err := hostapi.New(options)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		done <- server.Serve(ctx)
	}()

	t.Cleanup(func() {
		cancel()

		if err := server.Close(); err != nil {
			t.Error(err)
		}

		if err := <-done; err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})

	return server
}

func callHost[Result any](
	t *testing.T,
	socketPath string,
	method guestapi.Method,
	params any,
) Result {
	t.Helper()

	response := rawCall(t, socketPath, 1, method, params)
	if response.Error != nil {
		t.Fatalf("%s error = %+v", method, response.Error)
	}

	var result Result
	if err := json.Unmarshal(response.Result, &result, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}

	return result
}

func rawCall(
	t *testing.T,
	socketPath string,
	id uint64,
	method guestapi.Method,
	params any,
) guestapi.Response {
	t.Helper()

	conn := dialHost(t, socketPath)
	defer conn.Close()

	writeRequest(t, conn, id, method, params)

	var response guestapi.Response
	if err := guestapi.ReadFrame(conn, &response); err != nil {
		t.Fatal(err)
	}

	if response.ID != id {
		t.Fatalf("response ID = %d, want %d", response.ID, id)
	}

	return response
}

func writeRequest(
	t *testing.T,
	conn net.Conn,
	id uint64,
	method guestapi.Method,
	params any,
) {
	t.Helper()

	encoded, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}

	if err := guestapi.WriteFrame(conn, guestapi.Request{
		ID:     id,
		Method: method,
		Params: jsontext.Value(encoded),
	}); err != nil {
		t.Fatal(err)
	}
}

func dialHost(t *testing.T, socketPath string) net.Conn {
	t.Helper()

	dialer := net.Dialer{Timeout: testTimeout}

	conn, err := dialer.DialContext(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := conn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		_ = conn.Close()

		t.Fatal(err)
	}

	return conn
}

func assertTCPEcho(t *testing.T, port uint16, payload []byte) {
	t.Helper()

	dialer := net.Dialer{Timeout: testTimeout}

	conn, err := dialer.DialContext(
		t.Context(),
		"tcp4",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	if _, err := conn.Write(payload); err != nil {
		t.Fatal(err)
	}

	response := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, response); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(response, payload) {
		t.Fatalf("echo = %q, want %q", response, payload)
	}
}

func assertTCPDialFails(t *testing.T, port uint16) {
	t.Helper()

	dialer := net.Dialer{Timeout: 100 * time.Millisecond}

	conn, err := dialer.DialContext(
		t.Context(),
		"tcp4",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))),
	)
	if err == nil {
		_ = conn.Close()

		t.Fatalf("dial to released port %d succeeded", port)
	}
}

type tcpEchoServer struct {
	listener net.Listener
}

func startTCPEcho(t *testing.T) *tcpEchoServer {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			wg.Go(func() {
				defer conn.Close()

				_, _ = io.Copy(conn, conn)
			})
		}
	})

	t.Cleanup(func() {
		_ = listener.Close()

		wg.Wait()
	})

	return &tcpEchoServer{listener: listener}
}

func (s *tcpEchoServer) address() string {
	return s.listener.Addr().String()
}
