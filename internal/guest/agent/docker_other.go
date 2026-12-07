//go:build !linux

package agent

import (
	"context"
	"errors"
	"net"
)

func (s *Server) dialDocker(_ context.Context) (net.Conn, error) {
	return nil, errors.New("workload unavailable")
}
