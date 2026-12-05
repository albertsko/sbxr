package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

type agentGate struct {
	mu        sync.Mutex
	fence     guestapi.IdleStopResponse
	proxy     guestapi.ProxyGateRequest
	draining  bool
	confirmed bool
}

func (s *Server) idleStop(ctx context.Context, conn net.Conn, req guestapi.Request) guestapi.Response {
	if !isHostControlPeer(conn) {
		return errorResponse(req.ID, "forbidden", "physical host connection required")
	}

	var p guestapi.IdleStopRequest
	if req.ID == 0 || decodeParams(req.Params, &p) != nil || p.Version != guestapi.ActivityVersion ||
		p.Sequence == 0 || p.ObserverEpoch == 0 {
		return errorResponse(req.ID, errorInvalidRequest, "invalid idle request")
	}

	if !s.authorizedControl(conn, p.BootID, p.Token) {
		return errorResponse(req.ID, "forbidden", "guest control authorization failed")
	}

	return s.transitionIdle(ctx, req, p)
}

func (s *Server) transitionIdle(
	ctx context.Context,
	req guestapi.Request,
	p guestapi.IdleStopRequest,
) guestapi.Response {
	budget := time.Second

	switch string(req.Method) {
	case guestapi.MethodPrepareIdleStop:
		budget = guestapi.IdlePrepareTimeout
	case guestapi.MethodCommitIdleStop:
		budget = guestapi.IdleFenceLifetime
	}

	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	g := &s.idleGate
	g.mu.Lock()
	defer g.mu.Unlock()

	fence := guestapi.IdleStopResponse{IdleIdentity: p.IdleIdentity, Fence: p.Fence}

	denied := errorResponse(req.ID, "idle_unavailable", "idle fence is stale, busy, or unproven")
	if req.Method != guestapi.MethodPrepareIdleStop && (p.Fence == "" || fence != g.fence) {
		return errorResponse(req.ID, "idle_unavailable", "unknown or consumed fence")
	}

	if g.draining {
		if g.confirmed && req.Method == guestapi.MethodCommitIdleStop {
			return resultResponse(req.ID, fence)
		}

		return errorResponse(req.ID, "idle_unavailable", "generation is draining")
	}

	proxy := g.proxy

	proxy.Method = string(req.Method)
	switch string(req.Method) {
	case guestapi.MethodPrepareIdleStop:
		if reason := s.reserveIdle(ctx, &fence); reason != "" {
			return errorResponse(req.ID, "idle_unavailable", reason)
		}

		proxy = g.proxy
		proxy.Method = guestapi.ProxyInspectPrepare
	case guestapi.MethodAbortIdleStop:
		// A lost prepare reply can put the abort behind the proof's admission lock.
		// Once the identity matches, finish cleanup even if the caller has left.
		cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer done()

		ctx = cleanup
	case guestapi.MethodCommitIdleStop:
		proxy.Method = guestapi.ProxyInspectCommit
	default:
		return denied
	}

	if req.Method != guestapi.MethodAbortIdleStop {
		if err := s.epochs.begin(ctx); err != nil {
			s.abortReservation(ctx, proxy)
			return errorResponse(req.ID, "idle_unavailable", "observer busy")
		}
		defer s.epochs.end()

		raw, reason := s.proveIdle(ctx, proxy, p.IdleIdentity)
		if reason != "" {
			s.abortReservation(ctx, proxy)
			return errorResponse(req.ID, "idle_unavailable", reason)
		}

		if req.Method == guestapi.MethodPrepareIdleStop {
			proxy.ObserverEpoch, proxy.Sequence = raw.ObserverEpoch, raw.Sequence
		}
	}

	proxy.Method = string(req.Method)
	proxy.Fence = fence.Fence

	if req.Method == guestapi.MethodCommitIdleStop {
		g.draining = true // An uncertain IPC result must never reopen the outgoing generation.
	}

	accepted, err := s.proxyTransition(ctx, proxy)
	if req.Method == guestapi.MethodPrepareIdleStop && (err != nil || !accepted) {
		s.abortReservation(ctx, proxy)
	}

	if err != nil {
		return errorResponse(req.ID, "idle_unavailable", "proxy transition unavailable")
	}

	if !accepted {
		if req.Method == guestapi.MethodCommitIdleStop {
			g.draining = false
			g.fence = guestapi.IdleStopResponse{}
		}

		return errorResponse(req.ID, "idle_unavailable", "proxy reservation invalid or expired")
	}

	switch string(req.Method) {
	case guestapi.MethodAbortIdleStop:
		g.fence = guestapi.IdleStopResponse{}
	case guestapi.MethodPrepareIdleStop:
		g.proxy, g.fence = proxy, fence
	case guestapi.MethodCommitIdleStop:
		if err := s.shutdown(ctx); err != nil {
			return denied
		}

		g.confirmed = true
	}

	return resultResponse(req.ID, fence)
}

// The caller holds the shell admission lock until the aggregate proof is complete.
func (s *Server) reserveIdle(ctx context.Context, fence *guestapi.IdleStopResponse) string {
	if fence.Fence == "" {
		var nonce [32]byte
		rand.Read(nonce[:])
		fence.Fence = hex.EncodeToString(nonce[:])
	} else if decoded, err := hex.DecodeString(fence.Fence); err != nil ||
		len(decoded) != 32 || fence.Fence == s.idleGate.fence.Fence {
		return "invalid or reused prepare nonce"
	}

	proxy := guestapi.ProxyGateRequest{
		Method:        guestapi.ProxyReserveIdle,
		Fence:         fence.Fence,
		ObserverEpoch: 0,
		Sequence:      0,
	}

	ok, err := s.proxyTransition(ctx, proxy)
	if err != nil {
		s.abortReservation(ctx, proxy)
		return "proxy reservation unavailable"
	}

	if !ok {
		return "proxy reservation busy"
	}

	s.idleGate.proxy, s.idleGate.fence = proxy, *fence

	return ""
}

func (s *Server) proveIdle(
	ctx context.Context,
	req guestapi.ProxyGateRequest,
	id guestapi.IdleIdentity,
) (guestapi.GuestActivity, string) {
	a, raw, err := s.collectActivity(ctx, req)
	if err != nil {
		return raw, err.Error()
	}

	return raw, idleMismatch(a, id)
}

func (s *Server) abortReservation(ctx context.Context, proxy guestapi.ProxyGateRequest) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()

	proxy.Method = guestapi.MethodAbortIdleStop
	_, _ = s.proxyTransition(cleanup, proxy)
}

func idleMismatch(a guestapi.GuestActivity, id guestapi.IdleIdentity) string {
	if !a.Complete {
		return "incomplete inventory: " + a.Reason
	}

	if a.Counts != (guestapi.GuestCounts{}) {
		return "guest activity present"
	}

	if id.Version != a.Version || id.BootID != a.BootID ||
		id.ObserverEpoch != a.ObserverEpoch || id.Sequence != a.Sequence {
		return "aggregate guest identity changed"
	}

	return ""
}

func (s *Server) proxyTransition(ctx context.Context, req guestapi.ProxyGateRequest) (bool, error) {
	path := filepath.Join(filepath.Dir(s.config.TrustSocket), "activity.sock")

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return false, fmt.Errorf("connect proxy admission owner: %w", err)
	}

	defer func() { _ = conn.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if err := guestapi.WriteFrame(conn, req); err != nil {
		return false, fmt.Errorf("write proxy gate request: %w", err)
	}

	var response guestapi.ProxyGateResponse
	if err := guestapi.ReadFrame(conn, &response); err != nil {
		return false, fmt.Errorf("read proxy gate response: %w", err)
	}

	return response.Accepted, nil
}
