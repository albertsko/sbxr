package agent

import (
	"context"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func (s *Server) enginePeers(ctx context.Context, request guestapi.Request) guestapi.Response {
	if err := decodeParams(request.Params, &struct{}{}); err != nil {
		return errorResponse(request.ID, errorInvalidRequest, err.Error())
	}

	ctx, cancel := context.WithTimeout(ctx, s.config.InformationWait)
	defer cancel()

	count, err := enginePeerCount(ctx, s.config.Systemctl)
	if err != nil {
		s.logger.DebugContext(ctx, "private engine peer observation failed", logKeyError, err)
		return errorResponse(request.ID, errorInternal, "private engine peer inventory unavailable")
	}

	return resultResponse(request.ID, guestapi.EnginePeers{Direct: count})
}
