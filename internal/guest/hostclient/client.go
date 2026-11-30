// Package hostclient calls the physical-host guest API from an sbxr guest.
package hostclient

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const defaultCallTimeout = 10 * time.Second

// Options contains plain host-client runtime options.
type Options struct {
	Dial        func(context.Context) (net.Conn, error)
	CallTimeout time.Duration
}

// Client calls the physical-host guest API.
type Client struct {
	dial        func(context.Context) (net.Conn, error)
	callTimeout time.Duration
	nextID      atomic.Uint64
}

// RemoteError is an error returned by the physical-host guest API.
type RemoteError struct {
	Code    string
	Message string
}

func (e *RemoteError) Error() string {
	return e.Code + ": " + e.Message
}

// New returns a physical-host guest API client.
func New(options Options) *Client {
	if options.Dial == nil {
		options.Dial = DialVSock
	}

	if options.CallTimeout <= 0 {
		options.CallTimeout = defaultCallTimeout
	}

	return &Client{
		dial:        options.Dial,
		callTimeout: options.CallTimeout,
		nextID:      atomic.Uint64{},
	}
}

// Admit requests transactional physical-host port bindings.
func (c *Client) Admit(
	ctx context.Context,
	request guestapi.PortsAdmitRequest,
) (guestapi.PortsAdmitResponse, error) {
	var response guestapi.PortsAdmitResponse
	if err := c.call(ctx, guestapi.MethodPortsAdmit, request, &response); err != nil {
		return guestapi.PortsAdmitResponse{}, err
	}

	return response, nil
}

// Commit assigns an admitted transaction to a Docker container.
func (c *Client) Commit(ctx context.Context, request guestapi.PortsCommitRequest) error {
	var response guestapi.PortsCommitResponse

	return c.call(ctx, guestapi.MethodPortsCommit, request, &response)
}

// Abort releases an uncommitted port admission.
func (c *Client) Abort(ctx context.Context, request guestapi.PortsAbortRequest) error {
	var response guestapi.PortsAbortResponse

	return c.call(ctx, guestapi.MethodPortsAbort, request, &response)
}

// Release releases every admission owned by a Docker container.
func (c *Client) Release(ctx context.Context, request guestapi.PortsReleaseRequest) error {
	var response guestapi.PortsReleaseResponse

	return c.call(ctx, guestapi.MethodPortsRelease, request, &response)
}

// Reconcile releases admissions for containers absent from dockerd.
func (c *Client) Reconcile(ctx context.Context, request guestapi.PortsReconcileRequest) error {
	var response guestapi.PortsReconcileResponse

	return c.call(ctx, guestapi.MethodPortsReconcile, request, &response)
}

// TrustSnapshot fetches this VM's complete public trust snapshot.
func (c *Client) TrustSnapshot(ctx context.Context) (guestapi.TrustSnapshot, error) {
	var response guestapi.TrustSnapshot
	if err := c.call(
		ctx,
		guestapi.MethodTrustSnapshot,
		guestapi.TrustSnapshotRequest{},
		&response,
	); err != nil {
		return guestapi.TrustSnapshot{}, err
	}

	return response, nil
}

func (c *Client) call(ctx context.Context, method guestapi.Method, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, c.callTimeout)
	defer cancel()

	encoded, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("marshal %s request: %w", method, err)
	}

	conn, err := c.dial(ctx)
	if err != nil {
		return fmt.Errorf("dial physical-host guest API: %w", err)
	}
	defer func() { _ = conn.Close() }()

	stopClose := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return fmt.Errorf("set physical-host guest API deadline: %w", err)
		}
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
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %w", ctx.Err(), err)
	}

	if deadline, ok := ctx.Deadline(); ok &&
		!time.Now().Before(deadline) &&
		errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("%w: %w", context.DeadlineExceeded, err)
	}

	return err
}
