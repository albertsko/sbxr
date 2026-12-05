package agent

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func (s *Server) bindControl(conn net.Conn, request guestapi.Request) guestapi.Response {
	if !isHostControlPeer(conn) {
		return errorResponse(request.ID, "forbidden", "physical host connection required")
	}

	var params guestapi.BindControlRequest
	if request.ID == 0 || decodeParams(request.Params, &params) != nil {
		return errorResponse(request.ID, errorInvalidRequest, "invalid control binding")
	}

	bootID, err := readBootID(s.config.BootIDPath)
	if err != nil || bootID != params.BootID {
		return errorResponse(request.ID, "forbidden", "guest boot identity mismatch")
	}

	key, ok := controlDigest(params.Token)
	if !ok {
		return errorResponse(request.ID, errorInvalidRequest, "invalid control token")
	}

	if !s.controlKey.CompareAndSwap(nil, &key) {
		bound := s.controlKey.Load()
		if subtle.ConstantTimeCompare(bound[:], key[:]) != 1 {
			return errorResponse(request.ID, "forbidden", "guest control is already bound")
		}
	}

	return resultResponse(
		request.ID,
		guestapi.BindControlResponse{
			Bound:             true,
			DockerInputFrames: request.Method == guestapi.MethodBindControlCapabilities,
		},
	)
}

func controlDigest(value string) ([sha256.Size]byte, bool) {
	if len(value) != hex.EncodedLen(sha256.Size) {
		return [sha256.Size]byte{}, false
	}

	token, err := hex.DecodeString(value)
	if err != nil {
		return [sha256.Size]byte{}, false
	}

	return sha256.Sum256(token), true
}
