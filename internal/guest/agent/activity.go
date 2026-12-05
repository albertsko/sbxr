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

	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	// Serialize collection, not just publication: a slower earlier proxy
	// response must not turn a retired source tuple into a newer epoch.
	if err := s.epochs.begin(ctx); err != nil {
		return errorResponse(request.ID, errorInternal, "guest observer busy")
	}
	defer s.epochs.end()

	a, _, err := s.collectActivity(ctx, guestapi.ProxyGateRequest{})
	if err != nil {
		return errorResponse(request.ID, errorInternal, err.Error())
	}

	return resultResponse(request.ID, a)
}

// Called exactly once per proof with the observation gate held. A fence
// uses the same aggregate sequence owner as polling, but rereads live units.
func (s *Server) collectActivity(
	ctx context.Context,
	req guestapi.ProxyGateRequest,
) (guestapi.GuestActivity, guestapi.GuestActivity, error) {
	var empty guestapi.GuestActivity

	boot, err := readBootID(s.config.BootIDPath)
	if err != nil {
		return empty, empty, fmt.Errorf("guest boot identity unavailable")
	}

	before := s.localActivityMark()

	raw, err := s.proxyObservation(ctx, req)
	if err != nil {
		return empty, empty, fmt.Errorf("engine inventory unavailable")
	}

	observation := raw

	observation.BootID = boot

	// Executor presence is positive evidence only. An engine-only solve may never start a process.
	executing, executorErr := buildExecutors(ctx, executorCgroups, executorBundles)
	mergeBuildExecutors(&observation, executing, executorErr)

	if count, err := shellScopeCount(); err == nil && !s.config.UnscopedShell {
		observation.Counts.HostShell = max(count, before.streams)
	} else {
		observation.Reason = "shell_scope_unavailable"
	}

	units, ok := s.units.observation()
	if ok && req.Method != "" {
		live, available := s.liveUnits(ctx)
		units.Count = max(units.Count, live.Count)
		ok = available
	}

	if ok {
		observation.Counts.HostShell = max(observation.Counts.HostShell, units.Count)
	} else {
		observation.Reason = "unit_observer_unavailable"
	}

	if peers, err := enginePeerCount(ctx, s.config.Systemctl); err == nil {
		combined := uint64(observation.Counts.Connections) + uint64(peers)
		observation.Counts.Connections = uint32(min(combined, math.MaxUint32))
	} else {
		observation.Reason = "private_ingress_unavailable"
	}

	after := s.localActivityMark()

	wireEpoch, err := s.epochs.assign(observerSources{proxy: observation.ObserverEpoch, unitGaps: after.gaps})
	if err != nil {
		return empty, empty, fmt.Errorf("guest observer epoch unavailable")
	}

	if before != after {
		observation.Reason = "inventory_changed"
	}

	// Engine counts follow work independently of its submitting peer. Admission counts cover the live submitters.
	observation.Complete = observation.Complete && observation.Reason == ""

	sample := observationSample{
		proxy: observation.Sequence, units: after.unitSequence, shells: after.shellSequence,
		counts: observation.Counts, complete: observation.Complete,
	}

	wireSequence, err := s.sequence.publish(wireEpoch, sample)
	if err != nil {
		return empty, empty, fmt.Errorf("guest observation sequence unavailable")
	}

	observation.ObserverEpoch, observation.Sequence = wireEpoch, wireSequence

	return observation, raw, nil
}

type localActivityMark struct {
	gaps, unitSequence, shellSequence uint64
	streams                           uint32
}

func (s *Server) localActivityMark() localActivityMark {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()

	return localActivityMark{
		gaps: s.units.gaps.Load(), unitSequence: s.units.sequence.Load(), shellSequence: s.shellSequence,
		streams: uint32(min(uint64(len(s.sessions)), math.MaxUint32)),
	}
}

func (s *Server) proxyObservation(ctx context.Context, req guestapi.ProxyGateRequest) (guestapi.GuestActivity, error) {
	path := filepath.Join(filepath.Dir(s.config.TrustSocket), "activity.sock")

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return guestapi.GuestActivity{}, fmt.Errorf("connect guest observer: %w", err)
	}

	defer func() { _ = conn.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if err := guestapi.WriteFrame(conn, req); err != nil {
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
