package dockerproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/hostclient"
)

func TestUpgradeWithBodyAndBufferedProtocolBytes(t *testing.T) {
	t.Parallel()
	testUpgradeWithBody(t, false)
}

func TestFramedUpgradeWithInputEOF(t *testing.T) {
	t.Parallel()
	testUpgradeWithBody(t, true)
}

func testUpgradeWithBody(t *testing.T, framed bool) {
	t.Helper()

	const (
		requestBody    = `{"Detach":false}`
		clientProtocol = "client protocol bytes"
		serverProtocol = "server protocol bytes"
	)

	//nolint:usetesting // t.TempDir can exceed the Unix socket limit.
	socketDir, err := os.MkdirTemp(
		"",
		"sbxr-upgrade-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })

	dockerSocket := filepath.Join(socketDir, "docker.sock")

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", dockerSocket)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	upstreamDone := make(chan error, 1)
	sawEOF := make(chan struct{})
	resume := make(chan struct{})

	go func() {
		upstreamDone <- serveUpgradeTestConnection(
			listener,
			requestBody,
			clientProtocol,
			serverProtocol,
			func(conn net.Conn) error {
				if !framed {
					return nil
				}

				close(sawEOF)

				select {
				case <-resume:
				case <-t.Context().Done():
					return t.Context().Err()
				}

				if _, err := io.WriteString(conn, "after EOF"); err != nil {
					return fmt.Errorf("write after stdin EOF: %w", err)
				}

				return nil
			},
		)
	}()

	host := hostclient.New(hostclient.Options{
		Dial: func(context.Context) (net.Conn, error) {
			return nil, fmt.Errorf("unexpected host API call")
		},
	})

	proxy, err := New(Options{
		DockerSocket: dockerSocket,
		HostClient:   host,
		Logger:       slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	finished := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)

		proxy.ServeHTTP(w, r)
	}))

	server.Config.ConnState = proxy.activity.connection
	if framed {
		server.Listener = guestListener{server.Listener}
	}

	server.Start()
	t.Cleanup(server.Close)

	client, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	request := fmt.Sprintf(
		"POST /exec/example/start HTTP/1.1\r\n"+
			"Host: docker\r\n"+
			"Connection: Upgrade\r\n"+
			"Upgrade: tcp\r\n"+
			"Content-Length: %d\r\n\r\n%s%s",
		len(requestBody),
		requestBody,
		clientProtocol,
	)
	if framed {
		// #nosec G115 -- The fixed request fits in one frame.
		request = string(
			binary.BigEndian.AppendUint16([]byte{0}, uint16(len(request))),
		) + request
	}

	if _, err := io.WriteString(client, request); err != nil {
		t.Fatal(err)
	}

	reader := bufio.NewReader(client)

	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusSwitchingProtocols)
	}

	gotProtocol := make([]byte, len(serverProtocol))
	if _, err := io.ReadFull(reader, gotProtocol); err != nil {
		t.Fatal(err)
	}

	if string(gotProtocol) != serverProtocol {
		t.Fatalf("server protocol bytes = %q, want %q", gotProtocol, serverProtocol)
	}

	if proxy.activity.snapshot().Counts.Connections != 1 || proxy.activity.acceptedConnections() != 1 {
		t.Fatal("hijacked relay disappeared while the client direction was still open")
	}

	if framed {
		if _, err := client.Write([]byte{0, 0, 0}); err != nil {
			t.Fatal(err)
		}

		select {
		case <-sawEOF:
		case <-time.After(time.Second):
			t.Fatal("engine did not see input EOF")
		}

		if proxy.activity.snapshot().Counts.Connections != 1 || proxy.activity.acceptedConnections() != 1 {
			t.Fatal("input EOF released the active hijack before engine response completion")
		}

		close(resume)

		trailer, err := io.ReadAll(reader)
		if err != nil || string(trailer) != "after EOF" {
			t.Fatalf("post-EOF response = %q, err = %v", trailer, err)
		}
	}

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}

	if err := <-upstreamDone; err != nil {
		t.Fatal(err)
	}

	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("hijacked relay did not finish after client close")
	}

	if proxy.activity.snapshot().Counts.Connections != 0 || proxy.activity.acceptedConnections() != 0 {
		t.Fatal("closed hijack remained in activity or diagnostics")
	}
}

func TestTunnelClientFullCloseDiffersFromHalfClose(t *testing.T) {
	t.Parallel()

	socketDir, err := os.MkdirTemp("", "sbxr-peer-") //nolint:usetesting // t.TempDir can exceed the Unix socket limit.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })

	listener, err := net.ListenUnix(
		"unix",
		&net.UnixAddr{Name: filepath.Join(socketDir, "peer.sock"), Net: "unix"},
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	client, err := net.DialUnix("unix", nil, listener.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = client.Close() })

	server, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = server.Close() })

	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	var one [1]byte
	if _, err := server.Read(one[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("read after half-close = %v, want EOF", err)
	}

	closed, err := tunnelClientFullyClosed(server)
	if err != nil {
		t.Fatal(err)
	}

	if closed {
		t.Fatal("client write half-close was classified as a full close")
	}

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}

	closed, err = tunnelClientFullyClosed(server)
	if err != nil {
		t.Fatal(err)
	}

	if !closed {
		t.Fatal("client full close was classified as a half-close")
	}
}

func serveUpgradeTestConnection(
	listener net.Listener,
	wantBody string,
	wantProtocol string,
	responseProtocol string,
	afterEOF func(net.Conn) error,
) error {
	connection, err := listener.Accept()
	if err != nil {
		return fmt.Errorf("accept upstream connection: %w", err)
	}
	defer func() { _ = connection.Close() }()

	reader := bufio.NewReader(connection)

	request, err := http.ReadRequest(reader)
	if err != nil {
		return fmt.Errorf("read upstream request: %w", err)
	}

	defer func() { _ = request.Body.Close() }()

	body, err := io.ReadAll(request.Body)
	if err != nil {
		return fmt.Errorf("read upstream request body: %w", err)
	}

	if !bytes.Equal(body, []byte(wantBody)) {
		return fmt.Errorf("upstream request body = %q, want %q", body, wantBody)
	}

	protocol := make([]byte, len(wantProtocol))
	if _, err := io.ReadFull(reader, protocol); err != nil {
		return fmt.Errorf("read upstream protocol bytes: %w", err)
	}

	if !bytes.Equal(protocol, []byte(wantProtocol)) {
		return fmt.Errorf("upstream protocol bytes = %q, want %q", protocol, wantProtocol)
	}

	if _, err := fmt.Fprintf(
		connection,
		"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n%s",
		responseProtocol,
	); err != nil {
		return fmt.Errorf("write upstream response: %w", err)
	}

	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		return fmt.Errorf("set deadline for tunnel close: %w", err)
	}

	if _, err := reader.ReadByte(); err == nil {
		return errors.New("unexpected client byte after tunnel response")
	} else if !errors.Is(err, io.EOF) {
		return fmt.Errorf("read client EOF: %w", err)
	}

	return afterEOF(connection)
}
