package runtime

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/albertsko/sbxr/internal/host/relay"
	"github.com/albertsko/sbxr/internal/proto"
)

func listen(path string) (net.Listener, error) {
	// Only the exclusive VM lock holder may replace stale socket files.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale socket: %w", err)
	}

	var lc net.ListenConfig

	l, err := lc.Listen(context.Background(), "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}

	return l, nil
}

func acceptGuest(l net.Listener, token string) (net.Conn, error) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return nil, fmt.Errorf("accept supervisor: %w", err)
		}

		err = authenticate(conn, token)
		if err == nil {
			return conn, nil
		}

		_ = conn.Close()
		// An interrupted guest connect can leave an empty stream before PID 1 retries.
		if !errors.Is(err, errEmptyStream) {
			return nil, err
		}
	}
}

var (
	errEmptyStream = errors.New("supervisor disconnected before greeting")
	errGreeting    = errors.New("invalid or incomplete supervisor greeting")
)

func authenticate(conn net.Conn, token string) error {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	var hello proto.Hello

	input := &io.LimitedReader{R: conn, N: 1024}
	if err := json.NewDecoder(input).Decode(&hello); err != nil {
		if input.N == 1024 {
			return errEmptyStream
		}

		return errGreeting
	}

	if subtle.ConstantTimeCompare([]byte(hello.Token), []byte(token)) != 1 || !hello.Disk {
		return fmt.Errorf("%w: authentication or disk mount failed", errGreeting)
	}

	_ = conn.SetReadDeadline(time.Time{})

	return nil
}

func exchange(conn net.Conn, request proto.Request) (proto.Response, error) {
	var response proto.Response

	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return response, fmt.Errorf("send %s: %w", request.Op, err)
	}

	if err := json.NewDecoder(io.LimitReader(conn, 16<<20)).Decode(&response); err != nil {
		return response, fmt.Errorf("receive %s: %w", request.Op, err)
	}

	if response.Error != "" {
		return response, errors.New(response.Error)
	}

	return response, nil
}

func handle(client net.Conn, guests <-chan net.Conn) {
	defer func() { _ = client.Close() }()

	_ = client.SetReadDeadline(time.Now().Add(10 * time.Second))

	buffer := bufio.NewReaderSize(client, 1<<20)
	line, err := buffer.ReadSlice('\n')

	var req proto.Request
	if err != nil || json.Unmarshal(line, &req) != nil {
		return
	}

	if req.Op == "force" {
		_ = json.NewEncoder(client).Encode(proto.Response{})

		forceExit()

		return
	}

	if req.Op != proto.OpStream && req.Op != proto.OpStop && req.Op != proto.OpStatus {
		return
	}

	var guest net.Conn

	select {
	case guest = <-guests:
	case <-time.After(10 * time.Second):
		var failure proto.Response

		failure.Error = "guest is not responding"
		_ = json.NewEncoder(client).Encode(failure)

		return
	}

	defer func() { _ = guest.Close() }()

	_ = client.SetReadDeadline(time.Time{})

	if req.Op == proto.OpStream {
		if err := json.NewEncoder(guest).Encode(req); err != nil {
			return
		}

		go func() {
			_, _ = io.Copy(guest, buffer)
			_ = guest.Close()
		}()

		_, _ = io.Copy(client, guest)

		return
	}

	go func() {
		_, _ = io.Copy(io.Discard, client)
		_ = guest.Close()
	}()

	response, err := exchange(guest, req)
	if err != nil {
		response.Error = err.Error()
	}

	_ = json.NewEncoder(client).Encode(response)
}

// libkrun owns this process. Exiting ends all vCPUs and releases the disk lock.
func forceExit() {
	os.Exit(0)
}

func serve(ctx context.Context, control, supervisor net.Listener, token string, ready io.Writer, launch proto.Request, dockerPath string) error {
	first, err := acceptGuest(supervisor, token)
	if err != nil {
		return err
	}

	state := "ready"
	if _, err := exchange(first, launch); err != nil {
		state = "repair"
	}

	_ = first.Close()

	guests := make(chan net.Conn, 1)
	if dockerPath != "" {
		if err := relay.Docker(ctx, dockerPath, guests); err != nil {
			_, _ = fmt.Fprintf(ready, "Docker relay unavailable: %v\n", err)
		}
	}

	go func() {
		for {
			client, err := control.Accept()
			if err != nil {
				return
			}

			go handle(client, guests)
		}
	}()

	if _, err := fmt.Fprintln(ready, state); err != nil {
		return fmt.Errorf("notify coordinator: %w", err)
	}

	return supplyGuests(ctx, supervisor, token, guests)
}

func supplyGuests(ctx context.Context, supervisor net.Listener, token string, guests chan<- net.Conn) error {
	for {
		next, err := acceptGuest(supervisor, token)
		if errors.Is(err, errGreeting) {
			// A failed reconnect must not interrupt existing sessions or the VM.
			slog.WarnContext(ctx, "rejected guest connection", "error", err)
			continue
		}

		if err != nil {
			return err
		}

		select {
		case guests <- next:
		case <-ctx.Done():
			_ = next.Close()
			return nil
		}
	}
}
