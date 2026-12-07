package agent

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/albertsko/sbxr/internal/vm"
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
		default:
			response = s.dispatch(ctx, request)
		}

		if err := guestapi.WriteFrame(conn, response); err != nil {
			return fmt.Errorf("write guestapi response: %w", err)
		}

		if (request.Method == guestapi.MethodShutdown || request.Method == proto.WorkloadStop) &&
			response.Error == nil {
			return s.shutdown(ctx) // Start shutdown only after its acknowledgement is on the transport.
		}
	}
}

func (s *Server) dropCleanCache(ctx context.Context, conn net.Conn, req guestapi.Request) guestapi.Response {
	var params guestapi.BindControlRequest
	if req.ID == 0 || decodeParams(req.Params, &params) != nil ||
		!s.authorizedControl(conn, params.BootID, params.Token) {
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

	if s.config.Workload != nil {
		switch string(request.Method) {
		case proto.WorkloadInitialize:
			return s.initializeWorkload(ctx, request)
		case proto.WorkloadStatus:
			return resultResponse(request.ID, s.config.Workload.Status())
		case proto.WorkloadStop:
			var params struct{}
			if err := decodeParams(request.Params, &params); err != nil {
				return errorResponse(request.ID, errorInvalidRequest, err.Error())
			}

			return resultResponse(request.ID, guestapi.ShutdownResponse{Accepted: true})
		}
	}

	switch request.Method {
	case guestapi.MethodDockerCancel:
		var params guestapi.DockerSessionRequest
		if err := decodeParams(request.Params, &params); err != nil {
			return errorResponse(request.ID, errorInvalidRequest, err.Error())
		}

		if err := validateSessionID(params.SessionID); err != nil {
			return errorResponse(request.ID, errorInvalidRequest, err.Error())
		}

		s.cancelDockerSession(params.SessionID)

		return resultResponse(request.ID, struct{}{})
	case guestapi.MethodExecCancel:
		var params guestapi.ExecCancelRequest
		if err := decodeParams(request.Params, &params); err != nil {
			return errorResponse(request.ID, errorInvalidRequest, err.Error())
		}

		if err := validateSessionID(params.SessionID); err != nil {
			return errorResponse(request.ID, errorInvalidRequest, err.Error())
		}

		s.cancelExecSession(params.SessionID)

		return resultResponse(request.ID, struct{}{})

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
	case guestapi.MethodTrustSnapshot, guestapi.MethodTrustUpdate, guestapi.MethodTrustReport:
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
	if s.config.Workload != nil {
		// The host may close its connection after receiving the stop acknowledgement.
		err := s.config.Workload.Stop(context.Background())
		if err != nil {
			s.logger.Error("stop workload", logKeyError, err)
		}

		if s.config.PowerOff != nil {
			s.config.PowerOff()
		}

		if err != nil {
			return fmt.Errorf("shutdown guest: %w", err)
		}

		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, s.config.InformationWait)
	defer cancel()

	action := systemdShutdownAction(runtime.GOARCH)

	// #nosec G204 -- Systemctl is trusted startup configuration, never protocol input.
	if output, err := s.commandCombinedOutput(ctx, s.config.Systemctl, "--no-block", action); err != nil {
		return fmt.Errorf("request systemd %s: %w: %s", action, err, output)
	}

	return nil
}

func systemdShutdownAction(goarch string) string {
	if goarch == "amd64" {
		return "reboot" // libkrun's x86 machine has an i8042 reset device but no ACPI power-off device.
	}

	return "poweroff"
}

func (s *Server) initializeWorkload(ctx context.Context, request guestapi.Request) guestapi.Response {
	var params proto.Initialize
	if err := decodeParams(request.Params, &params); err != nil {
		return errorResponse(request.ID, errorInvalidRequest, err.Error())
	}

	var config vm.Config
	if err := decodeParams(params.Config, &config); err != nil {
		return errorResponse(request.ID, errorInvalidRequest, err.Error())
	}

	if err := config.Validate(runtime.GOARCH); err != nil {
		return errorResponse(request.ID, errorInvalidRequest, err.Error())
	}

	status, err := s.config.Workload.Start(ctx, params.Name, config.Image.Config, params.CAPEM)
	if err != nil {
		return errorResponse(request.ID, errorInvalidRequest, err.Error())
	}

	return resultResponse(request.ID, status)
}
