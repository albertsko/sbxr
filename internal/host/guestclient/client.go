// Package guestclient connects host-side code to a guest agent socket.
package guestclient

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	callTimeout      = 5 * time.Second
	trustCallTimeout = 30 * time.Second
)

// Client calls one guest agent through its host-side unix socket.
type Client struct {
	socketPath string
	nextID     atomic.Uint64
}

// RemoteError is an error returned by the guest agent.
type RemoteError struct {
	Code    string
	Message string
}

func (e *RemoteError) Error() string {
	return e.Code + ": " + e.Message
}

// New returns a client for socketPath.
func New(socketPath string) *Client {
	return &Client{
		socketPath: socketPath,
		nextID:     atomic.Uint64{},
	}
}

// Ping checks that the guest control plane is responding.
func (c *Client) Ping(ctx context.Context) error {
	var response guestapi.PingResponse
	if err := c.call(ctx, guestapi.MethodPing, guestapi.PingRequest{}, &response); err != nil {
		return err
	}

	if response.Message != "pong" {
		return fmt.Errorf("ping guest agent: unexpected message %q", response.Message)
	}

	return nil
}

// Info reports the guest boot, kernel, systemd, and Docker state.
func (c *Client) Info(ctx context.Context) (guestapi.InfoResponse, error) {
	var response guestapi.InfoResponse
	if err := c.call(ctx, guestapi.MethodInfo, guestapi.InfoRequest{}, &response); err != nil {
		return guestapi.InfoResponse{}, err
	}

	return response, nil
}

// Shutdown asks systemd in the guest to power off cleanly.
func (c *Client) Shutdown(ctx context.Context) error {
	var response guestapi.ShutdownResponse
	if err := c.call(ctx, guestapi.MethodShutdown, guestapi.ShutdownRequest{}, &response); err != nil {
		return err
	}

	if !response.Accepted {
		return errors.New("guest agent did not accept shutdown")
	}

	return nil
}

// UpdateTrust publishes one complete public trust snapshot inside the guest.
func (c *Client) UpdateTrust(
	ctx context.Context,
	snapshot guestapi.TrustSnapshot,
) (guestapi.TrustUpdateResponse, error) {
	var response guestapi.TrustUpdateResponse
	if err := c.callWithTimeout(
		ctx,
		trustCallTimeout,
		guestapi.MethodTrustUpdate,
		snapshot,
		&response,
	); err != nil {
		return guestapi.TrustUpdateResponse{}, err
	}

	return response, nil
}

// TrustReport returns public trust metadata for one guest container.
func (c *Client) TrustReport(
	ctx context.Context,
	containerID string,
) (guestapi.TrustReportResponse, error) {
	var response guestapi.TrustReportResponse
	if err := c.call(
		ctx,
		guestapi.MethodTrustReport,
		guestapi.TrustReportRequest{ContainerID: containerID},
		&response,
	); err != nil {
		return guestapi.TrustReportResponse{}, err
	}

	return response, nil
}

func (c *Client) call(ctx context.Context, method guestapi.Method, params, result any) error {
	return c.callWithTimeout(ctx, callTimeout, method, params, result)
}

func (c *Client) callWithTimeout(
	ctx context.Context,
	timeout time.Duration,
	method guestapi.Method,
	params, result any,
) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return fmt.Errorf("dial guest agent: %w", err)
	}
	defer func() { _ = conn.Close() }()

	stopClose := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return fmt.Errorf("set guest agent deadline: %w", err)
		}
	}

	if err := guestapi.WriteFrame(conn, guestapi.Hello{
		Version: guestapi.ProtocolVersion,
		Stream:  guestapi.StreamControl,
		Shell:   nil,
	}); err != nil {
		return contextOrError(ctx, fmt.Errorf("write guest agent hello: %w", err))
	}

	encoded, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("marshal %s request: %w", method, err)
	}

	id := c.nextID.Add(1)
	if err := guestapi.WriteFrame(conn, guestapi.Request{
		ID:     id,
		Method: method,
		Params: jsontext.Value(encoded),
	}); err != nil {
		return contextOrError(ctx, fmt.Errorf("write %s request: %w", method, err))
	}

	var response guestapi.Response
	if err := guestapi.ReadFrame(conn, &response); err != nil {
		return contextOrError(ctx, fmt.Errorf("read %s response: %w", method, err))
	}

	if response.ID != id {
		return fmt.Errorf("%s response ID = %d, want %d", method, response.ID, id)
	}

	if response.Error != nil {
		return &RemoteError{
			Code:    response.Error.Code,
			Message: response.Error.Message,
		}
	}

	if err := json.Unmarshal(response.Result, result, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("unmarshal %s response: %w", method, err)
	}

	return nil
}

func contextOrError(ctx context.Context, err error) error {
	if ctx.Err() == nil {
		return err
	}

	return fmt.Errorf("%w: %w", ctx.Err(), err)
}
