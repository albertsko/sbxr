package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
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

func (s *Server) transitionIdle(ctx context.Context, req guestapi.Request, p guestapi.IdleStopRequest) guestapi.Response {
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

	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	proxy := g.proxy

	proxy.Method = string(req.Method)
	switch string(req.Method) {
	case guestapi.MethodPrepareIdleStop:
		if p.Fence != "" {
			return denied
		}
		// Capture raw proxy identity before the aggregate check so changes
		// between that check and proxy reservation invalidate the operation.
		raw, err := s.proxyObservation(ctx)
		if err != nil || !raw.Complete {
			return errorResponse(req.ID, "idle_unavailable", "proxy observation unavailable: "+raw.Reason)
		}

		proxy.ObserverEpoch, proxy.Sequence = raw.ObserverEpoch, raw.Sequence

		var nonce [32]byte
		rand.Read(nonce[:])
		fence.Fence = hex.EncodeToString(nonce[:])
	case guestapi.MethodAbortIdleStop:
		g.fence = guestapi.IdleStopResponse{}
	case guestapi.MethodCommitIdleStop:
	default:
		return denied
	}

	if req.Method != guestapi.MethodAbortIdleStop {
		if reason := s.idleMismatch(ctx, p.IdleIdentity); reason != "" {
			if req.Method == guestapi.MethodCommitIdleStop {
				// A local invalidation (for example a completed shell) must release its proxy reservation too.
				g.fence = guestapi.IdleStopResponse{}
				proxy.Method = guestapi.MethodAbortIdleStop
				proxy.Fence = fence.Fence
				_, _ = s.proxyTransition(ctx, proxy)
			}

			return errorResponse(req.ID, "idle_unavailable", reason)
		}
	}

	proxy.Fence = fence.Fence

	if req.Method == guestapi.MethodCommitIdleStop {
		// An uncertain IPC result must never reopen the outgoing generation.
		g.draining = true
	}

	accepted, err := s.proxyTransition(ctx, proxy)
	if err != nil {
		return errorResponse(req.ID, "idle_unavailable", "proxy transition failed: "+err.Error())
	}

	if !accepted {
		if req.Method == guestapi.MethodCommitIdleStop {
			g.draining = false
			g.fence = guestapi.IdleStopResponse{}
		}

		return errorResponse(req.ID, "idle_unavailable", "proxy reservation invalid or expired")
	}

	switch string(req.Method) {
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

func (s *Server) idleMismatch(ctx context.Context, id guestapi.IdleIdentity) string {
	if !s.unitsIdleNow(ctx) {
		return "live unit inventory is busy or unavailable"
	}

	resp := s.activity(ctx, guestapi.Request{ID: 1, Method: guestapi.MethodActivity, Params: []byte("{}")})

	var a guestapi.GuestActivity

	if resp.Error != nil || json.Unmarshal(resp.Result, &a) != nil {
		return "aggregate guest inventory unavailable"
	}

	if !a.Complete || a.Counts != (guestapi.GuestCounts{}) || id.Version != a.Version || id.BootID != a.BootID ||
		id.ObserverEpoch != a.ObserverEpoch || id.Sequence != a.Sequence {
		return fmt.Sprintf("aggregate guest observation changed: complete=%t reason=%s sequence=%d counts=%+v", a.Complete, a.Reason, a.Sequence, a.Counts)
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
