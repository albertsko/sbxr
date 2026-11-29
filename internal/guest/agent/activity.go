package agent

import (
	"context"
	"fmt"
	"math"
	"net"
	"path/filepath"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func (s *Server) activity(ctx context.Context, request guestapi.Request) guestapi.Response {
	if err := decodeParams(request.Params, &struct{}{}); err != nil {
		return errorResponse(request.ID, errorInvalidRequest, err.Error())
	}

	boot, err := readBootID(s.config.BootIDPath)
	if err != nil {
		return errorResponse(request.ID, errorInternal, "guest boot identity unavailable")
	}

	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	observation, err := s.proxyObservation(ctx)
	if err != nil {
		return errorResponse(request.ID, errorInternal, "guest proxy observation unavailable")
	}

	observation.ObserverEpoch ^= s.activitySalt
	observation.ObserverEpoch ^= s.units.gaps.Load() << 1
	observation.Sequence += s.units.sequence.Load()
	observation.BootID = boot
	// Partial sources can explain activity. They cannot authorize shutdown.
	observation.Complete = false

	if count, err := shellScopeCount(); err == nil && !s.config.UnscopedShell {
		observation.Counts.HostShell = count
	}

	if units := s.units.latest.Load(); units != nil {
		observation.Counts.HostShell = max(observation.Counts.HostShell, units.Count)
	}

	if peers, err := enginePeerCount(ctx, s.config.Systemctl); err == nil {
		combined := uint64(observation.Counts.Connections) + uint64(peers)
		observation.Counts.Connections = uint32(min(combined, math.MaxUint32))
	}

	return resultResponse(request.ID, observation)
}

func (s *Server) proxyObservation(ctx context.Context) (guestapi.GuestActivity, error) {
	path := filepath.Join(filepath.Dir(s.config.TrustSocket), "activity.sock")

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return guestapi.GuestActivity{}, fmt.Errorf("connect guest observer: %w", err)
	}

	defer func() { _ = conn.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if err := guestapi.WriteFrame(conn, struct{}{}); err != nil {
		return guestapi.GuestActivity{}, fmt.Errorf("request guest observation: %w", err)
	}

	var result guestapi.GuestActivity
	if err := guestapi.ReadFrame(conn, &result); err != nil {
		return guestapi.GuestActivity{}, fmt.Errorf("read guest observation: %w", err)
	}

	if result.Version != guestapi.ActivityVersion || result.ObserverEpoch == 0 || result.Sequence == 0 {
		return guestapi.GuestActivity{}, fmt.Errorf("unsupported guest observer version %d or identity", result.Version)
	}

	return result, nil
}
