package unixpeer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
)

// DialContext connects to a Unix socket and authenticates the peer as the current user.
func DialContext(ctx context.Context, socket string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("dial Unix socket: %w", err)
	}

	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("connection is not a Unix socket")
	}

	peer, err := Credentials(unixConn)
	if err != nil || int64(peer.UID) != int64(os.Getuid()) {
		_ = conn.Close()
		return nil, errors.New("unix socket peer UID rejected")
	}

	return conn, nil
}
