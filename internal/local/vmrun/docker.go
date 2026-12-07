package vmrun

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/proto/dockerstream"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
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

				guest, err := dialDocker(ctx, filepath.Join(run, "agent.sock"))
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

				_ = dockerstream.Relay(ctx, conn, dockerstream.GuestStream(guest))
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

func dialDocker(ctx context.Context, socket string) (net.Conn, error) {
	handshake, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	guest, err := (&net.Dialer{}).DialContext(handshake, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("dial guest: %w", err)
	}

	stop := context.AfterFunc(handshake, func() { _ = guest.Close() })
	defer stop()

	if err := dockerHandshake(guest); err != nil {
		_ = guest.Close()
		return nil, err
	}

	return guest, nil
}

func dockerHandshake(guest net.Conn) error {
	if err := guest.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return fmt.Errorf("set Docker handshake deadline: %w", err)
	}

	if err := guestapi.WriteFrame(
		guest,
		guestapi.Hello{Version: guestapi.ProtocolVersion, Stream: "docker", Shell: nil},
	); err != nil {
		return fmt.Errorf("request Docker stream: %w", err)
	}

	var ack struct {
		Error string `json:"error"`
	}
	if err := guestapi.ReadFrame(guest, &ack); err != nil {
		return fmt.Errorf("read Docker dial acknowledgment: %w", err)
	}

	if ack.Error != "" {
		return errors.New(ack.Error)
	}

	if err := guest.SetDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clear Docker handshake deadline: %w", err)
	}

	return nil
}
