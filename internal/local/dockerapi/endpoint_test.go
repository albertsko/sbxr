package dockerapi

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const unixNetwork = "unix"

func TestEndpointRelaysHTTPHijackAndHalfClose(t *testing.T) {
	t.Parallel()

	dir := shortSocketDir(t)
	targetPath := filepath.Join(dir, "target.sock")
	targetListener := listenUnix(t, targetPath)

	mux := http.NewServeMux()
	mux.HandleFunc("/_ping", func(response http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(response, "OK")
	})
	mux.HandleFunc("/hijack", hijackEcho)

	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 2 * time.Second,
	}

	serverDone := make(chan error, 1)
	go func() {
		serverDone <- server.Serve(targetListener)
	}()

	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("close target HTTP server: %v", err)
		}

		if err := <-serverDone; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve target HTTP server: %v", err)
		}
	})

	endpointPath := filepath.Join(dir, "docker.sock")

	endpoint, err := New(Options{
		SocketPath: endpointPath,
		Reserve: reserveDial(func(ctx context.Context) (net.Conn, error) {
			var dialer net.Dialer

			return dialer.DialContext(ctx, unixNetwork, targetPath)
		}),
		Logger: testLogger(t),
	})
	if err != nil {
		t.Fatal(err)
	}

	serveEndpoint(t, endpoint)

	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer

			return dialer.DialContext(ctx, unixNetwork, endpointPath)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)

	client := &http.Client{Transport: transport}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://docker/_ping", nil)
	if err != nil {
		t.Fatal(err)
	}

	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}

	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()

	if readErr != nil {
		t.Fatal(readErr)
	}

	if closeErr != nil {
		t.Fatal(closeErr)
	}

	if response.StatusCode != http.StatusOK || string(body) != "OK" {
		t.Fatalf("GET /_ping = %d %q, want 200 %q", response.StatusCode, body, "OK")
	}

	conn := dialUnix(t, endpointPath)
	defer func() { _ = conn.Close() }()

	if _, err := io.WriteString(conn,
		"POST /hijack HTTP/1.1\r\n"+
			"Host: docker\r\n"+
			"Connection: Upgrade\r\n"+
			"Upgrade: sbxr-test\r\n\r\n"+
			"payload\n"); err != nil {
		t.Fatal(err)
	}

	waitForActiveConnections(t, endpoint, 1)

	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	reader := bufio.NewReader(conn)

	statusLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(statusLine, " 101 ") {
		t.Fatalf("hijack status line = %q, want status 101", statusLine)
	}

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}

		if line == "\r\n" {
			break
		}
	}

	echo, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	if string(echo) != "backend-open:payload" {
		t.Fatalf("hijack response = %q, want %q", echo, "backend-open:payload")
	}

	waitForActiveConnections(t, endpoint, 0)
}

func TestEndpointCancelsDialWhenClientDisconnects(t *testing.T) {
	t.Parallel()

	dir := shortSocketDir(t)
	dialResult := make(chan error, 1)
	released := make(chan struct{})

	endpoint, err := New(Options{
		SocketPath: filepath.Join(dir, "docker.sock"),
		Reserve: func() (Dial, func()) {
			return func(ctx context.Context) (net.Conn, error) {
				<-ctx.Done()

				dialResult <- ctx.Err()

				return nil, ctx.Err()
			}, func() { close(released) }
		},
		Logger: testLogger(t),
	})
	if err != nil {
		t.Fatal(err)
	}

	serveEndpoint(t, endpoint)

	conn := dialUnix(t, endpoint.socketPath)
	waitForActiveConnections(t, endpoint, 1)

	select {
	case <-released:
		t.Fatal("released while client waited for backend")
	default:
	}

	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-dialResult:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Dial context error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Dial context was not canceled after the client disconnected")
	}

	waitForActiveConnections(t, endpoint, 0)

	select {
	case <-released:
	case <-time.After(2 * time.Second):
		t.Fatal("client disconnect did not release activity")
	}
}

func TestEndpointFullClientCloseClosesIdleBackend(t *testing.T) {
	t.Parallel()

	dir := shortSocketDir(t)
	backendPath := filepath.Join(dir, "backend.sock")

	backendListener, err := net.ListenUnix(
		unixNetwork,
		&net.UnixAddr{Name: backendPath, Net: unixNetwork},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backendListener.Close() }()

	endpoint, err := New(Options{
		SocketPath: filepath.Join(dir, "docker.sock"),
		Reserve: reserveDial(func(ctx context.Context) (net.Conn, error) {
			var dialer net.Dialer

			return dialer.DialContext(ctx, unixNetwork, backendPath)
		}),
		Logger: testLogger(t),
	})
	if err != nil {
		t.Fatal(err)
	}

	serveEndpoint(t, endpoint)

	client := dialUnix(t, endpoint.socketPath)

	backend, err := backendListener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = backend.Close() }()

	waitForActiveConnections(t, endpoint, 1)

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}

	if err := backend.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	buffer := make([]byte, 1)

	count, err := backend.Read(buffer)
	if count != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("backend Read() = %d, %v, want 0, EOF", count, err)
	}

	waitForActiveConnections(t, endpoint, 0)
}

func TestEndpointSocketSafety(t *testing.T) {
	t.Parallel()

	t.Run("permissions", func(t *testing.T) {
		t.Parallel()

		dir := shortSocketDir(t)
		path := filepath.Join(dir, "host", "docker.sock")
		endpoint := newUnusedEndpoint(t, path)

		parentInfo, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}

		if got := parentInfo.Mode().Perm(); got != 0o700 {
			t.Errorf("socket directory mode = %04o, want 0700", got)
		}

		socketInfo, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}

		if got := socketInfo.Mode().Perm(); got != 0o600 {
			t.Errorf("socket mode = %04o, want 0600", got)
		}

		if err := endpoint.Close(); err != nil {
			t.Fatal(err)
		}

		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("socket after Close: %v, want not exist", err)
		}
	})

	t.Run("stale socket", func(t *testing.T) {
		t.Parallel()

		dir := shortSocketDir(t)
		path := filepath.Join(dir, "docker.sock")
		stale := listenUnix(t, path)
		stale.SetUnlinkOnClose(false)

		if err := stale.Close(); err != nil {
			t.Fatal(err)
		}

		endpoint := newUnusedEndpoint(t, path)
		if err := endpoint.Close(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("active socket", func(t *testing.T) {
		t.Parallel()

		dir := shortSocketDir(t)
		path := filepath.Join(dir, "docker.sock")
		active := listenUnix(t, path)
		t.Cleanup(func() { _ = active.Close() })

		_, err := New(Options{
			SocketPath: path,
			Reserve:    reserveDial(unusedDial),
			Logger:     testLogger(t),
		})
		if err == nil || !strings.Contains(err.Error(), "already accepting") {
			t.Fatalf("New() error = %v, want active-socket error", err)
		}
	})

	t.Run("symlink", func(t *testing.T) {
		t.Parallel()

		dir := shortSocketDir(t)

		target := filepath.Join(dir, "target")
		if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}

		path := filepath.Join(dir, "docker.sock")
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}

		_, err := New(Options{
			SocketPath: path,
			Reserve:    reserveDial(unusedDial),
			Logger:     testLogger(t),
		})
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("New() error = %v, want symlink error", err)
		}

		data, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}

		if string(data) != "keep" {
			t.Fatalf("symlink target = %q, want %q", data, "keep")
		}
	})

	t.Run("regular file", func(t *testing.T) {
		t.Parallel()

		dir := shortSocketDir(t)

		path := filepath.Join(dir, "docker.sock")
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, err := New(Options{
			SocketPath: path,
			Reserve:    reserveDial(unusedDial),
			Logger:     testLogger(t),
		})
		if err == nil || !strings.Contains(err.Error(), "not a socket") {
			t.Fatalf("New() error = %v, want regular-file error", err)
		}
	})
}

func TestEndpointRejectsLongSocketPath(t *testing.T) {
	t.Parallel()

	path := filepath.Join(shortSocketDir(t), strings.Repeat("x", 120))

	_, err := New(Options{
		SocketPath: path,
		Reserve:    reserveDial(unusedDial),
		Logger:     testLogger(t),
	})
	if err == nil || !strings.Contains(err.Error(), "socket path") {
		t.Fatalf("New() error = %v, want socket-path-length error", err)
	}
}

func hijackEcho(response http.ResponseWriter, _ *http.Request) {
	hijacker, ok := response.(http.Hijacker)
	if !ok {
		http.Error(response, "hijacking unavailable", http.StatusInternalServerError)

		return
	}

	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()

	if _, err := buffered.WriteString(
		"HTTP/1.1 101 Switching Protocols\r\n" +
			"Connection: Upgrade\r\n" +
			"Upgrade: sbxr-test\r\n\r\n",
	); err != nil {
		return
	}

	if err := buffered.Flush(); err != nil {
		return
	}

	payload, err := buffered.ReadString('\n')
	if err != nil {
		return
	}

	if err := conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		return
	}

	state := "unexpected-data"

	_, readErr := buffered.ReadByte()
	if errors.Is(readErr, io.EOF) {
		state = "backend-eof"
	} else {
		var netErr net.Error
		if errors.As(readErr, &netErr) && netErr.Timeout() {
			state = "backend-open"
		}
	}

	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return
	}

	if _, err := buffered.WriteString(state + ":" + strings.TrimSuffix(payload, "\n")); err != nil {
		return
	}

	_ = buffered.Flush()
}

func serveEndpoint(t *testing.T, endpoint *Endpoint) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)
	go func() {
		done <- endpoint.Serve(ctx)
	}()

	t.Cleanup(func() {
		cancel()

		if err := endpoint.Close(); err != nil {
			t.Errorf("close endpoint: %v", err)
		}

		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("serve endpoint: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("Serve did not stop")
		}
	})
}

func newUnusedEndpoint(t *testing.T, path string) *Endpoint {
	t.Helper()

	endpoint, err := New(Options{
		SocketPath: path,
		Reserve:    reserveDial(unusedDial),
		Logger:     testLogger(t),
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = endpoint.Close() })

	return endpoint
}

func reserveDial(dial Dial) func() (Dial, func()) {
	return func() (Dial, func()) { return dial, nil }
}

func unusedDial(context.Context) (net.Conn, error) {
	return nil, errors.New("unused Dial function")
}

func listenUnix(t *testing.T, path string) *net.UnixListener {
	t.Helper()

	listener, err := net.ListenUnix(unixNetwork, &net.UnixAddr{Name: path, Net: unixNetwork})
	if err != nil {
		t.Fatal(err)
	}

	return listener
}

func dialUnix(t *testing.T, path string) *net.UnixConn {
	t.Helper()

	conn, err := net.DialUnix(unixNetwork, nil, &net.UnixAddr{Name: path, Net: unixNetwork})
	if err != nil {
		t.Fatal(err)
	}

	return conn
}

func shortSocketDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "sbxr-da-") //nolint:usetesting // t.TempDir can exceed the macOS Unix socket limit.
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove test socket directory: %v", err)
		}
	})

	return dir
}

func waitForActiveConnections(t *testing.T, endpoint *Endpoint, want int) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()

	for {
		if got := endpoint.ActiveConnections(); got == want {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("ActiveConnections() = %d, want %d", endpoint.ActiveConnections(), want)
		case <-ticker.C:
		}
	}
}

func testLogger(t *testing.T) *slog.Logger {
	t.Helper()

	return slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug}))
}
