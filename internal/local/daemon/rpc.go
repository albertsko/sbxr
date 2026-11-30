package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"

	"github.com/albertsko/sbxr/internal/host/audit"

	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/logging"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

var (
	errNotFound   = errors.New("not found")
	errConflict   = errors.New("conflict")
	errPolicyDeny = errors.New("policy denied")
)

func (daemon *Daemon) handleConnection(ctx context.Context, conn *net.UnixConn) {
	defer func() {
		_ = conn.Close()
	}()

	peer, err := socketPeer(conn)
	if err != nil {
		daemon.logger.WarnContext(ctx, "daemon peer credential check failed", logging.Err(err))
		return
	}

	if peer.uid != daemon.ownerUID || peer.pid <= 0 {
		daemon.logger.WarnContext(ctx, "daemon peer credentials denied")
		return
	}

	reader := jsonrpc.NewReader(conn)
	writer := jsonrpc.NewWriter(conn)

	for {
		request, err := reader.ReadRequest()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				rpcError := &jsonrpc.Error{
					Code:    jsonrpc.ErrorInvalidRequest,
					Message: err.Error(),
					Data:    jsonrpc.ErrorData{Code: api.ErrorCodeUsage},
				}
				if writeErr := writer.WriteError(0, rpcError); writeErr != nil {
					daemon.logger.DebugContext(ctx, "daemon invalid-request response failed", logging.Err(writeErr))
				}
			}

			return
		}

		handled, end, streamErr := daemon.handleStreamingRequest(
			ctx,
			conn,
			peer,
			writer,
			request,
		)
		if streamErr != nil {
			daemon.logger.DebugContext(ctx, "daemon stream ended", logging.Err(streamErr))
		}

		if end {
			return
		}

		if handled {
			continue
		}

		result, callErr := daemon.dispatch(ctx, peer, request)
		if callErr != nil {
			if err := writer.WriteError(request.ID, rpcError(callErr)); err != nil {
				return
			}

			continue
		}

		if err := writer.WriteResult(request.ID, result); err != nil {
			return
		}

		if request.Method == api.MethodDaemonStop {
			daemon.requestStop()
			return
		}
	}
}

func (daemon *Daemon) handleStreamingRequest(
	ctx context.Context,
	conn *net.UnixConn,
	peer shellPeer,
	writer *jsonrpc.Writer,
	request jsonrpc.Request,
) (bool, bool, error) {
	switch request.Method { //nolint:exhaustive // Only streaming methods are handled here.
	case api.MethodHostShell:
		return true, true, daemon.serveShell(ctx, conn, peer, writer, request)
	case api.MethodEgressDenied:
		var params api.EgressDeniedRequest
		if err := request.DecodeParams(&params); err != nil {
			writeErr := writer.WriteError(request.ID, rpcError(invalidParams(err)))
			if writeErr != nil {
				return true, true, fmt.Errorf("write streaming request error: %w", writeErr)
			}

			return true, false, nil
		}

		if !params.Follow {
			return false, false, nil
		}

		return true, true, daemon.serveDeniedEgressFollow(ctx, conn, writer, request, params)
	default:
		return false, false, nil
	}
}

//nolint:cyclop,gocognit,funlen // The switch is the protocol's auditable method allowlist.
func (daemon *Daemon) dispatch(ctx context.Context, peer shellPeer, request jsonrpc.Request) (any, error) {
	switch request.Method {
	case api.MethodDaemonStatus:
		var params api.DaemonStatusRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.status(), nil

	case api.MethodDaemonStop:
		var params api.DaemonStopRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return api.DaemonStopResult{Accepted: true}, nil

	case api.MethodHostCreate:
		var params api.HostCreateRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.createHost(ctx, params.Name)

	case api.MethodHostList:
		var params api.HostListRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return api.HostListResult{Hosts: daemon.status().Hosts}, nil

	case api.MethodHostStatus:
		var params api.HostStatusRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		actor, ok := daemon.host(params.Name)
		if !ok {
			return nil, fmt.Errorf("%w: host VM %q", errNotFound, params.Name)
		}

		return api.HostStatusResult{Host: actor.status()}, nil

	case api.MethodHostStart:
		var params api.HostStartRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		actor, ok := daemon.host(params.Name)
		if !ok {
			return nil, fmt.Errorf("%w: host VM %q", errNotFound, params.Name)
		}

		if err := actor.wake(ctx, audit.Manual, actor.adminEpoch.Load()); err != nil {
			return nil, err
		}

		return api.HostStartResult{Host: actor.status()}, nil

	case api.MethodHostStop:
		var params api.HostStopRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		actor, ok := daemon.host(params.Name)
		if !ok {
			return nil, fmt.Errorf("%w: host VM %q", errNotFound, params.Name)
		}

		if err := actor.stop(ctx); err != nil {
			return nil, err
		}

		return api.HostStopResult{Host: actor.status()}, nil

	case api.MethodHostRemove:
		var params api.HostRemoveRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.removeHostVM(ctx, params.Name)

	case api.MethodHostUse:
		var params api.HostUseRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.useHost(ctx, params.Name)

	case api.MethodConfigWrite:
		var params api.ConfigWriteRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.writeConfig(ctx, params)

	case api.MethodConfigStatus:
		var params api.ConfigStatusRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.configStatus(), nil

	case api.MethodEgressList:
		var params api.EgressListRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.listEgress(params.Host)

	case api.MethodEgressAllow:
		var params api.EgressAllowRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.allowEgress(ctx, params)

	case api.MethodEgressDeny:
		var params api.EgressDenyRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.denyEgress(ctx, params)

	case api.MethodEgressRemove:
		var params api.EgressRemoveRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.removeEgress(ctx, params)

	case api.MethodEgressDenied:
		var params api.EgressDeniedRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		if params.Follow {
			return nil, errors.New("Egress.Denied follow must use the streaming dispatcher")
		}

		return daemon.deniedEgress(ctx, params)

	case api.MethodEgressAllowLast:
		var params api.EgressAllowLastRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.allowLastEgress(ctx, params)

	case api.MethodCredAdd:
		var params api.CredAddRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.addCredential(ctx, params)

	case api.MethodCredList:
		var params api.CredListRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.listCredentials(params.Host)

	case api.MethodCredRemove:
		var params api.CredRemoveRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.removeCredential(ctx, params)

	case api.MethodCredTest:
		var params api.CredTestRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.testCredential(ctx, params)

	case api.MethodCARotate:
		var params api.CARotateRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.rotateCA(ctx, params)

	case api.MethodCAExport:
		var params api.CAExportRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.exportCA(params)

	case api.MethodDoctorContainer:
		var params api.DoctorContainerRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return daemon.doctorContainer(ctx, params)

	case api.MethodHostShell:
		return nil, errors.New("Host.Shell must use the streaming dispatcher")
	case api.MethodHostShellResize:
		var params api.HostShellResizeRequest
		if err := request.DecodeParams(&params); err != nil {
			return nil, invalidParams(err)
		}

		return struct{}{}, daemon.resizeShell(ctx, peer, params)

	default:
		return nil, &jsonrpc.Error{
			Code:    jsonrpc.ErrorMethodNotFound,
			Message: fmt.Sprintf("method %q is not supported", request.Method),
			Data:    jsonrpc.ErrorData{Code: api.ErrorCodeUsage},
		}
	}
}

func invalidParams(err error) error {
	return &jsonrpc.Error{
		Code:    jsonrpc.ErrorInvalidParams,
		Message: err.Error(),
		Data:    jsonrpc.ErrorData{Code: api.ErrorCodeUsage},
	}
}

func rpcError(err error) *jsonrpc.Error {
	if existing, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return existing
	}

	code := api.ErrorCodeDaemonUnreachable
	number := jsonrpc.ErrorInternal

	switch {
	case errors.Is(err, errWakeFailed):
		code = api.ErrorCodeWakeFailed
	case errors.Is(err, errWakeTimeout):
		code = api.ErrorCodeWakeTimeout
	case errors.Is(err, errNotFound), errors.Is(err, state.ErrNotFound), errors.Is(err, os.ErrNotExist):
		code = api.ErrorCodeNotFound
	case errors.Is(err, errConflict), errors.Is(err, config.ErrConcurrentChange), errors.Is(err, os.ErrExist):
		code = api.ErrorCodeConflict
	case errors.Is(err, errPolicyDeny):
		code = api.ErrorCodePolicyDenied
	case config.IsConfigError(err):
		code = api.ErrorCodeConfigInvalid
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code = api.ErrorCodeDaemonUnreachable
	}

	return &jsonrpc.Error{
		Code:    number,
		Message: err.Error(),
		Data:    jsonrpc.ErrorData{Code: code},
	}
}

func (daemon *Daemon) serveShell(
	ctx context.Context,
	conn *net.UnixConn,
	peer shellPeer,
	writer *jsonrpc.Writer,
	request jsonrpc.Request,
) error {
	var params api.HostShellRequest
	if err := request.DecodeParams(&params); err != nil {
		return writeShellError(writer, request.ID, invalidParams(err))
	}

	actor, ok := daemon.host(params.Name)
	if !ok {
		return writeShellError(writer, request.ID, fmt.Errorf("%w: host VM %q", errNotFound, params.Name))
	}

	authority := actor.adminEpoch.Load()

	tracker, release := actor.admission.reserveDemand("host_shell")
	if release == nil {
		return writeShellError(writer, request.ID, errors.New("host VM admission is closed"))
	}
	defer release()

	peerCtx, cancelPeer := context.WithCancel(ctx)
	defer cancelPeer()

	stopWatching := watchShellPeer(peerCtx, conn, cancelPeer)

	session, err := actor.openShell(peerCtx, authority, tracker, peer, guestapi.ShellResize{
		Rows:    params.Rows,
		Columns: params.Columns,
	}, conn)

	stopWatching()

	if err != nil {
		return writeShellError(writer, request.ID, err)
	}

	defer session.close()

	shell := session.shell

	if err := writer.WriteResult(request.ID, api.HostShellResult{Capability: session.capability}); err != nil {
		return fmt.Errorf("write Host.Shell success response: %w", err)
	}

	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stop()

	done := make(chan error, 2)
	go relay(done, shell, conn)
	go relay(done, conn, shell)

	first := <-done

	session.close()

	_ = conn.Close()
	second := <-done

	return errors.Join(first, second)
}

func writeShellError(writer *jsonrpc.Writer, id jsonrpc.ID, err error) error {
	if writeErr := writer.WriteError(id, rpcError(err)); writeErr != nil {
		return fmt.Errorf("write Host.Shell error response: %w", writeErr)
	}

	return nil
}

func relay(done chan<- error, destination io.Writer, source io.Reader) {
	_, err := io.Copy(destination, source)
	done <- err
}
