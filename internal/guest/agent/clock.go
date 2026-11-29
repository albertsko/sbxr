package agent

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"math"
	"net"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

type clockState struct {
	mu        sync.Mutex
	challenge string
	issued    time.Duration
}

func (s *Server) clockSample(conn net.Conn, request guestapi.Request) guestapi.Response {
	if !isHostControlPeer(conn) {
		return errorResponse(request.ID, "forbidden", "physical host connection required")
	}

	var params guestapi.ClockSampleRequest
	if request.ID == 0 || decodeParams(request.Params, &params) != nil {
		return errorResponse(request.ID, errorInvalidRequest, "invalid clock sample request")
	}

	if !s.authorizedControl(conn, params.BootID, params.Token) {
		return errorResponse(request.ID, "forbidden", "guest control authorization failed")
	}

	if _, ok := controlDigest(params.Nonce); !ok {
		return errorResponse(request.ID, errorInvalidRequest, "invalid clock request nonce")
	}

	s.clock.mu.Lock()
	defer s.clock.mu.Unlock()

	var random [32]byte
	rand.Read(random[:])

	issued, err := clockBootTime()
	if err != nil {
		return errorResponse(request.ID, errorInternal, "read guest boot clock")
	}

	s.clock.issued = issued
	s.clock.challenge = hex.EncodeToString(random[:])

	return resultResponse(request.ID, guestapi.ClockSampleResponse{
		BootID: params.BootID, Nonce: params.Nonce, UnixNano: time.Now().UnixNano(), Challenge: s.clock.challenge,
	})
}

func (s *Server) clockAdjust(conn net.Conn, request guestapi.Request) guestapi.Response {
	if !isHostControlPeer(conn) {
		return errorResponse(request.ID, "forbidden", "physical host connection required")
	}

	var params guestapi.ClockAdjustRequest
	if request.ID == 0 || decodeParams(request.Params, &params) != nil {
		return errorResponse(request.ID, errorInvalidRequest, "invalid clock adjustment")
	}

	if !s.authorizedControl(conn, params.BootID, params.Token) {
		return errorResponse(request.ID, "forbidden", "guest control authorization failed")
	}

	s.clock.mu.Lock()
	defer s.clock.mu.Unlock()

	now, err := clockBootTime()
	if err != nil {
		return errorResponse(request.ID, errorInternal, "read guest boot clock")
	}

	target, ok := s.clock.consume(params, now)
	if !ok {
		return errorResponse(request.ID, errorInvalidRequest, "stale or invalid clock adjustment")
	}

	if err := setClockRealtime(target); err != nil {
		return errorResponse(request.ID, errorInternal, "set guest realtime: "+err.Error())
	}

	return resultResponse(request.ID, guestapi.ClockAdjustResponse{Challenge: params.Challenge})
}

// consume runs under mu. Neither a wall-clock step nor a replayed sample renews a challenge.
func (c *clockState) consume(params guestapi.ClockAdjustRequest, now time.Duration) (int64, bool) {
	if c.challenge == "" || c.challenge != params.Challenge {
		return 0, false
	}

	c.challenge = ""
	if c.issued < 0 || now < c.issued {
		return 0, false
	}

	age := now - c.issued
	if age > time.Second || params.HostUnixNano <= 0 || params.HostUnixNano > math.MaxInt64-int64(age) {
		return 0, false
	}

	return params.HostUnixNano + int64(age), true
}

func (s *Server) authorizedControl(conn net.Conn, bootID, token string) bool {
	if !isHostControlPeer(conn) {
		return false
	}

	current, err := readBootID(s.config.BootIDPath)
	if err != nil || bootID != current {
		return false
	}

	bound := s.controlKey.Load()
	key, ok := controlDigest(token)

	return ok && bound != nil && subtle.ConstantTimeCompare(key[:], bound[:]) == 1
}
