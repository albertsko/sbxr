package vmrun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/unixpeer"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
	"golang.org/x/sys/unix"
)

const shellEndpoint = "/v1/shell"

// Exec connects to the VM's versioned command stream.
func Exec(ctx context.Context, store vmstore.Store, name string, setup proto.ExecRequest) (net.Conn, error) {
	if err := paths.ValidateVMName(name); err != nil {
		return nil, fmt.Errorf("VM exec: %w", err)
	}

	if err := setup.Validate(); err != nil {
		return nil, fmt.Errorf("VM exec: %w", err)
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", controlPath(store, name))
	if err != nil {
		return nil, fmt.Errorf("dial VM exec: %w", err)
	}

	failed := true
	defer func() {
		if failed {
			_ = conn.Close()
		}
	}()

	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, fmt.Errorf("exec control is not a Unix socket")
	}

	peer, err := unixpeer.Credentials(unixConn)
	if err != nil || int64(peer.UID) != int64(os.Getuid()) {
		return nil, fmt.Errorf("VM control peer UID rejected")
	}

	data, err := json.Marshal(setup)
	if err != nil {
		return nil, fmt.Errorf("encode exec request: %w", err)
	}

	endpoint := "/v1/exec"
	if setup.Shell {
		endpoint = shellEndpoint
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://vm"+endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("create exec request: %w", err)
	}

	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", proto.ExecUpgrade)

	_ = conn.SetDeadline(time.Now().Add(40 * time.Second))
	if err := request.Write(conn); err != nil {
		return nil, fmt.Errorf("write exec request: %w", err)
	}

	reader := bufio.NewReader(conn)

	response, err := http.ReadResponse(reader, request)
	if err != nil {
		return nil, fmt.Errorf("read exec upgrade: %w", err)
	}

	if response.StatusCode != http.StatusSwitchingProtocols || response.Header.Get("Upgrade") != proto.ExecUpgrade {
		defer func() { _ = response.Body.Close() }()

		message, _ := io.ReadAll(io.LimitReader(response.Body, 4096))

		return nil, fmt.Errorf("VM exec: %s: %s", response.Status, message)
	}

	_ = conn.SetDeadline(time.Time{})
	failed = false

	return &execConnection{Conn: conn, reader: reader}, nil
}

type execConnection struct {
	net.Conn
	reader *bufio.Reader
}

func (c *execConnection) Read(data []byte) (int, error) {
	//nolint:wrapcheck // Preserve the io.Reader transport errors.
	return c.reader.Read(data)
}

func (h *hostControl) exec(writer http.ResponseWriter, request *http.Request) {
	if request.Header.Get("Upgrade") != proto.ExecUpgrade ||
		!strings.EqualFold(request.Header.Get("Connection"), "upgrade") {
		http.Error(writer, "exec requires sbxr-exec-v1 upgrade", http.StatusBadRequest)
		return
	}

	var setup proto.ExecRequest
	if err := json.UnmarshalRead(
		http.MaxBytesReader(writer, request.Body, 64<<10),
		&setup,
		json.RejectUnknownMembers(true),
	); err != nil {
		http.Error(writer, err.Error(), http.StatusBadRequest)
		return
	}

	setup.Shell = request.URL.Path == shellEndpoint
	if err := setup.Validate(); err != nil {
		http.Error(writer, err.Error(), http.StatusBadRequest)
		return
	}

	guest, err := h.guest.Exec(request.Context(), setup)
	if err != nil {
		http.Error(writer, err.Error(), http.StatusBadGateway)
		return
	}

	defer func() { _ = guest.Close() }()

	hijacker, ok := writer.(http.Hijacker)
	if !ok {
		http.Error(writer, "exec upgrade unavailable", http.StatusInternalServerError)
		return
	}

	client, buffer, err := hijacker.Hijack()
	if err != nil {
		return
	}

	defer func() { _ = client.Close() }()

	stopWatching := watchControlDisconnect(
		request.Context(),
		client,
		guest,
		func() error { return guest.Cancel(context.Background()) },
	)
	defer func() {
		if err := stopWatching(); err != nil {
			log, openErr := os.OpenFile(h.consolePath, os.O_APPEND|os.O_WRONLY, 0o600)
			if openErr == nil {
				defer func() { _ = log.Close() }()

				_, _ = fmt.Fprintf(log, "Exec cancellation: %v\n", err)
			}
		}
	}()

	if _, err := fmt.Fprintf(
		buffer,
		"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: %s\r\nX-Sbxr-Version: %s\r\n\r\n",
		proto.ExecUpgrade,
		writer.Header().Get("X-Sbxr-Version"),
	); err != nil {
		return
	}

	if err := buffer.Flush(); err != nil {
		return
	}

	stop := context.AfterFunc(request.Context(), func() { _ = guest.Close(); _ = client.Close() })
	defer stop()

	done := make(chan struct{})

	go func() { _, _ = io.Copy(guest, buffer); _ = guest.Close(); close(done) }()

	_, _ = io.Copy(client, guest)
	_ = client.Close()

	<-done
}

// watchControlDisconnect observes a closed client while the proxy is blocked writing guest stdin.
func watchControlDisconnect(parent context.Context, client, guest net.Conn, cancelExec func() error) func() error {
	socket, ok := client.(*net.UnixConn)
	if !ok {
		return func() error { return nil }
	}

	raw, err := socket.SyscallConn()
	if err != nil {
		_ = guest.Close()
		return func() error { return nil }
	}

	ctx, cancel := context.WithCancel(parent)

	stopped := make(chan struct{})

	var cancelErr error

	go func() {
		defer close(stopped)

		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()

		for ctx.Err() == nil {
			closed := false

			err := raw.Control(func(fd uintptr) {
				// #nosec G115 -- Unix file descriptors fit signed 32-bit integers.
				// Darwin reports hangup with unread bytes only when read events are requested.
				descriptors := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN, Revents: 0}}
				_, pollErr := unix.Poll(descriptors, 100)
				closed = (pollErr != nil && !errors.Is(pollErr, unix.EINTR)) ||
					descriptors[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0
			})
			if err != nil || closed {
				cancelErr = cancelExec()

				_ = guest.Close()

				return
			}

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	return func() error { cancel(); <-stopped; return cancelErr }
}
