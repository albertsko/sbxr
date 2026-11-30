package agent

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	errorInvalidRequest = "invalid_request"
	errorUnknownMethod  = "unknown_method"
	errorInternal       = "internal"
)

func (s *Server) serveControl(ctx context.Context, conn net.Conn) error {
	for {
		var request guestapi.Request
		if err := guestapi.ReadFrame(conn, &request); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}

			return fmt.Errorf("read guestapi request: %w", err)
		}

		var response guestapi.Response

		switch string(request.Method) {
		case guestapi.MethodDropCleanCache:
			response = s.dropCleanCache(ctx, conn, request)
		case guestapi.MethodBindControl, guestapi.MethodBindControlCapabilities:
			response = s.bindControl(conn, request)
		case guestapi.MethodClockSample:
			response = s.clockSample(conn, request)
		case guestapi.MethodClockAdjust:
			response = s.clockAdjust(conn, request)
		case guestapi.MethodPrepareIdleStop, guestapi.MethodCommitIdleStop, guestapi.MethodAbortIdleStop:
			response = s.idleStop(ctx, conn, request)
		default:
			response = s.dispatch(ctx, request)
		}

		if err := guestapi.WriteFrame(conn, response); err != nil {
			return fmt.Errorf("write guestapi response: %w", err)
		}

		if request.Method == guestapi.MethodShutdown && response.Error == nil {
			// Start shutdown only after its acknowledgement is on the transport.
			return s.shutdown(ctx)
		}
	}
}

func (s *Server) dropCleanCache(ctx context.Context, conn net.Conn, req guestapi.Request) guestapi.Response {
	var params guestapi.BindControlRequest
	if req.ID == 0 || decodeParams(req.Params, &params) != nil || !s.authorizedControl(conn, params.BootID, params.Token) {
		return errorResponse(req.ID, "forbidden", "guest control authorization failed")
	}

	if s.cacheDropActive.CompareAndSwap(false, true) {
		go func() {
			defer s.cacheDropActive.Store(false)

			// Never sync or evict dirty pages. No activity or fence lock is held during reclaim.
			if err := os.WriteFile("/proc/sys/vm/drop_caches", []byte("1"), 0o600); err != nil {
				s.logger.DebugContext(ctx, "drop clean page cache", logKeyError, err)
			}
		}()
	}

	return resultResponse(req.ID, struct{}{})
}

func (s *Server) dispatch(ctx context.Context, request guestapi.Request) guestapi.Response {
	if request.ID == 0 {
		return errorResponse(request.ID, errorInvalidRequest, "request ID must be nonzero")
	}

	switch request.Method {
	case guestapi.MethodActivity:
		return s.activity(ctx, request)
	case guestapi.MethodEnginePeers:
		return s.enginePeers(ctx, request)
	case guestapi.MethodUnitActivity:
		if err := decodeParams(request.Params, &struct{}{}); err != nil {
			return errorResponse(request.ID, errorInvalidRequest, err.Error())
		}

		units, ok := s.units.observation()
		if !ok {
			return errorResponse(request.ID, errorInternal, "guest unit observation unavailable")
		}

		return resultResponse(request.ID, units)
	case guestapi.MethodShellScopes:
		if err := decodeParams(request.Params, &struct{}{}); err != nil {
			return errorResponse(request.ID, errorInvalidRequest, err.Error())
		}

		count, err := shellScopeCount()
		if err != nil || s.config.UnscopedShell {
			return errorResponse(request.ID, errorInternal, "shell scope inventory is unavailable")
		}

		return resultResponse(request.ID, guestapi.ShellScopesResponse{Populated: count})
	case guestapi.MethodPing:
		var params guestapi.PingRequest
		if err := decodeParams(request.Params, &params); err != nil {
			return errorResponse(request.ID, errorInvalidRequest, err.Error())
		}

		return resultResponse(request.ID, guestapi.PingResponse{Message: "pong"})
	case guestapi.MethodInfo:
		var params guestapi.InfoRequest
		if err := decodeParams(request.Params, &params); err != nil {
			return errorResponse(request.ID, errorInvalidRequest, err.Error())
		}

		info, err := s.info(ctx)
		if err != nil {
			return errorResponse(request.ID, errorInternal, err.Error())
		}

		return resultResponse(request.ID, info)
	case guestapi.MethodShutdown:
		var params guestapi.ShutdownRequest
		if err := decodeParams(request.Params, &params); err != nil {
			return errorResponse(request.ID, errorInvalidRequest, err.Error())
		}

		return resultResponse(request.ID, guestapi.ShutdownResponse{Accepted: true})
	case guestapi.MethodTrustUpdate, guestapi.MethodTrustReport:
		response, err := s.forwardTrust(ctx, request)
		if err != nil {
			return errorResponse(request.ID, errorInternal, "guest trust manager is unavailable")
		}

		return response
	case guestapi.MethodTrustSnapshot:
		return errorResponse(request.ID, errorUnknownMethod, fmt.Sprintf("unknown method %q", request.Method))
	default:
		return errorResponse(request.ID, errorUnknownMethod, fmt.Sprintf("unknown method %q", request.Method))
	}
}

func decodeParams(encoded []byte, params any) error {
	if err := json.Unmarshal(encoded, params, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("decode request parameters: %w", err)
	}

	return nil
}

func resultResponse(id uint64, result any) guestapi.Response {
	encoded, err := encodeResult(result)
	if err != nil {
		return errorResponse(id, errorInternal, err.Error())
	}

	return guestapi.Response{
		ID:     id,
		Result: encoded,
		Error:  nil,
	}
}

func errorResponse(id uint64, code, message string) guestapi.Response {
	return guestapi.Response{
		ID:     id,
		Result: nil,
		Error: &guestapi.ResponseError{
			Code:    code,
			Message: message,
		},
	}
}

func (s *Server) shutdown(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.config.InformationWait)
	defer cancel()

	action := systemdShutdownAction(runtime.GOARCH)

	// #nosec G204 -- Systemctl is trusted startup configuration, never protocol input.
	command := exec.CommandContext(ctx, s.config.Systemctl, "--no-block", action)
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("request systemd %s: %w: %s", action, err, output)
	}

	return nil
}

func systemdShutdownAction(goarch string) string {
	if goarch == "amd64" {
		// libkrun's x86 machine has an i8042 reset device but no ACPI power-off device.
		return "reboot"
	}

	return "poweroff"
}
