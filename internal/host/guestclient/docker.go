package guestclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// Docker opens a byte stream after the guest acknowledges its workload socket dial.
func (c *Client) Docker(ctx context.Context) (*DockerSession, error) {
	id, err := newSessionID()
	if err != nil {
		return nil, err
	}

	handshake, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(handshake, "unix", c.socketPath)
	if err != nil {
		return nil, fmt.Errorf("dial guest Docker stream: %w", err)
	}

	stop := context.AfterFunc(handshake, func() { _ = conn.Close() })
	defer stop()

	if err := dockerHandshake(conn, id); err != nil {
		_ = conn.Close()
		return nil, err
	}

	return &DockerSession{Conn: conn, client: c, id: id}, nil
}

// DockerSession retains the control-plane identity when data transport backpressure hides a close.
type DockerSession struct {
	net.Conn
	client *Client
	id     string
}

// Cancel closes the guest backend independently of the vsock data stream.
func (s *DockerSession) Cancel(ctx context.Context) error {
	return s.client.call(ctx, guestapi.MethodDockerCancel, guestapi.DockerSessionRequest{SessionID: s.id}, &struct{}{})
}

func dockerHandshake(conn net.Conn, id string) error {
	if err := conn.SetDeadline(time.Now().Add(callTimeout)); err != nil {
		return fmt.Errorf("set Docker handshake deadline: %w", err)
	}

	if err := guestapi.WriteFrame(
		conn,
		guestapi.Hello{Version: guestapi.ProtocolVersion, Stream: "docker", Shell: nil},
	); err != nil {
		return fmt.Errorf("request Docker stream: %w", err)
	}

	if err := guestapi.WriteFrame(conn, guestapi.DockerSessionRequest{SessionID: id}); err != nil {
		return fmt.Errorf("write Docker session: %w", err)
	}

	var ack struct {
		Error string `json:"error"`
	}
	if err := guestapi.ReadFrame(conn, &ack); err != nil {
		return fmt.Errorf("read Docker dial acknowledgment: %w", err)
	}

	if ack.Error != "" {
		return errors.New(ack.Error)
	}

	if err := conn.SetDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clear Docker handshake deadline: %w", err)
	}

	return nil
}
