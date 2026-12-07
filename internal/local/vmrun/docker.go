package vmrun

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/proto/dockerstream"
)

func startDocker(parent context.Context, run, console string, report func(error)) (func(), error) {
	listener, err := (&net.ListenConfig{}).Listen(parent, "unix", filepath.Join(run, "docker.sock"))
	if err != nil {
		return nil, fmt.Errorf("bind Docker socket: %w", err)
	}

	if err := os.Chmod(filepath.Join(run, "docker.sock"), 0o600); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("protect Docker socket: %w", err)
	}

	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })

	done := make(chan struct{})
	go func() {
		defer close(done)

		var connections sync.WaitGroup
		defer connections.Wait()

		for {
			conn, err := (peerListener{listener}).Accept()
			if err != nil {
				return
			}

			connections.Go(func() {
				defer func() { _ = conn.Close() }()

				guest, err := guestclient.New(filepath.Join(run, "agent.sock")).Docker(ctx)
				if report != nil {
					report(err)
				}

				if err != nil {
					log, openErr := os.OpenFile(console, os.O_APPEND|os.O_WRONLY, 0o600)
					if openErr == nil {
						_, _ = fmt.Fprintf(log, "Docker relay: %v\n", err)
						_ = log.Close()
					}

					return
				}

				relayDocker(ctx, conn, guest, func() {
					cancelDocker(guest.Cancel, console, report)
				})
			})
		}
	}()

	return sync.OnceFunc(func() { cancel(); _ = listener.Close(); <-done; stop() }), nil
}

func (h *hostControl) recordDocker(err error) {
	message := ""
	if err != nil {
		message = err.Error()
	}

	h.mu.Lock()
	h.dockerError = message
	h.mu.Unlock()
}

func relayDocker(ctx context.Context, client, guest net.Conn, cancelGuest func()) {
	cancelGuest = sync.OnceFunc(cancelGuest)

	stop := watchDockerDisconnect(ctx, client, guest, cancelGuest)
	defer stop()
	defer cancelGuest()

	_ = dockerstream.Relay(ctx, client, dockerstream.GuestStream(guest))
}

func watchDockerDisconnect(parent context.Context, client, guest net.Conn, cancelGuest func()) func() {
	socket, ok := client.(*net.UnixConn)
	if !ok {
		return func() {}
	}

	raw, err := socket.SyscallConn()
	if err != nil {
		cancelGuest()

		_ = guest.Close()

		return func() {}
	}

	ctx, cancel := context.WithCancel(parent)

	done := make(chan struct{})
	go func() {
		defer close(done)

		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()

		for {
			closed := false

			err := raw.Control(func(fd uintptr) { closed = dockerClientClosed(fd) })
			if err != nil || closed {
				cancelGuest()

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

	return func() { cancel(); <-done }
}

func cancelDocker(send func(context.Context) error, console string, report func(error)) {
	err := guestclient.CancelWithRetry(context.Background(), send)
	if err == nil {
		return
	}

	if report != nil {
		report(err)
	}

	log, openErr := os.OpenFile(console, os.O_APPEND|os.O_WRONLY, 0o600)
	if openErr == nil {
		_, _ = fmt.Fprintf(log, "Docker relay cancellation: %v\n", err)
		_ = log.Close()
	}
}
