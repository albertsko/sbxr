package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/albertsko/sbxr/internal/guest/dockerproxy/trust"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const maxTrustControlConnections = 16

func listenTrustControl(ctx context.Context, path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create guest trust runtime directory: %w", err)
	}

	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("guest trust control path exists and is not a socket")
		}

		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove stale guest trust control socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect guest trust control socket: %w", err)
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on guest trust control socket: %w", err)
	}

	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("set guest trust control socket mode: %w", err)
	}

	return listener, nil
}

func serveTrustControl(
	ctx context.Context,
	listener net.Listener,
	manager *trust.Manager,
) error {
	stopClose := context.AfterFunc(ctx, func() {
		_ = listener.Close()
	})
	defer stopClose()
	defer func() { _ = listener.Close() }()

	slots := make(chan struct{}, maxTrustControlConnections)

	var connections sync.WaitGroup

	for {
		conn, err := listener.Accept()
		if err != nil {
			connections.Wait()

			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}

			return fmt.Errorf("accept guest trust control connection: %w", err)
		}

		select {
		case slots <- struct{}{}:
			connections.Go(func() {
				defer func() { <-slots }()
				defer func() { _ = conn.Close() }()

				stopClose := context.AfterFunc(ctx, func() {
					_ = conn.Close()
				})
				defer stopClose()

				serveTrustRequest(ctx, conn, manager)
			})
		default:
			_ = conn.Close()
		}
	}
}

func serveTrustRequest(ctx context.Context, conn net.Conn, manager *trust.Manager) {
	var request guestapi.Request
	if err := guestapi.ReadFrame(conn, &request); err != nil {
		return
	}

	response := dispatchTrustRequest(ctx, request, manager)
	_ = guestapi.WriteFrame(conn, response)
}

func dispatchTrustRequest(
	ctx context.Context,
	request guestapi.Request,
	manager *trust.Manager,
) guestapi.Response {
	if request.ID == 0 {
		return trustErrorResponse(request.ID, "invalid_request", "request ID must be nonzero")
	}

	var result any

	switch request.Method {
	case guestapi.MethodTrustUpdate:
		var snapshot guestapi.TrustSnapshot
		if err := json.Unmarshal(request.Params, &snapshot, json.RejectUnknownMembers(true)); err != nil {
			return trustErrorResponse(request.ID, "invalid_request", "invalid trust snapshot")
		}

		containers, err := manager.Update(ctx, trust.Snapshot{
			Generation: snapshot.Generation,
			CAPEM:      snapshot.CAPEM,
			Inject:     snapshot.Inject,
		})
		if err != nil {
			return trustErrorResponse(request.ID, "internal", "public trust update failed")
		}

		result = guestapi.TrustUpdateResponse{
			Generation:        snapshot.Generation,
			RestartContainers: containers,
		}
	case guestapi.MethodTrustReport:
		var params guestapi.TrustReportRequest
		if err := json.Unmarshal(request.Params, &params, json.RejectUnknownMembers(true)); err != nil ||
			params.ContainerID == "" {
			return trustErrorResponse(request.ID, "invalid_request", "container ID is required")
		}

		report, err := manager.Report(params.ContainerID)
		if err != nil {
			return trustErrorResponse(request.ID, "not_found", "container trust report is unavailable")
		}

		result = guestapi.TrustReportResponse{
			Generation: report.Generation,
			Injected:   report.Injected,
			Skipped:    report.Skipped,
		}
	case guestapi.MethodPing,
		guestapi.MethodInfo,
		guestapi.MethodShutdown,
		guestapi.MethodTrustSnapshot:
		return trustErrorResponse(request.ID, "unknown_method", "unsupported trust method")
	default:
		return trustErrorResponse(request.ID, "unknown_method", "unsupported trust method")
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		return trustErrorResponse(request.ID, "internal", "encode trust response")
	}

	return guestapi.Response{
		ID:     request.ID,
		Result: jsontext.Value(encoded),
		Error:  nil,
	}
}

func trustErrorResponse(id uint64, code, message string) guestapi.Response {
	return guestapi.Response{
		ID:     id,
		Result: nil,
		Error: &guestapi.ResponseError{
			Code:    code,
			Message: message,
		},
	}
}
