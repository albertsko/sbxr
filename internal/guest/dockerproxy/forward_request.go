package dockerproxy

import (
	"context"
	"net"
	"net/http"
	"syscall"
	"time"
)

type clientConnectionKey struct{}

func withClientConnection(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, clientConnectionKey{}, conn)
}

// net/http cancels a request on read EOF, even when the peer can still read the response.
func forwardRequest(request *http.Request) (*http.Request, func()) {
	conn, ok := request.Context().Value(clientConnectionKey{}).(net.Conn)
	if !ok {
		return request, func() {}
	}

	if _, ok := conn.(syscall.Conn); !ok {
		return request, func() {}
	}

	switch conn.LocalAddr().Network() {
	case unixNetwork, "vsock":
	default:
		return request, func() {}
	}

	outgoing, finish := detachRequestCancellation(request)
	done := make(chan struct{})
	stop := context.AfterFunc(request.Context(), func() {
		defer close(done)

		// After SHUT_WR there will not be another read notification on this HTTP request.
		// Recheck the socket until the reader closes or response forwarding finishes.
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()

		for {
			if closed, _ := peerReaderClosed(conn); closed {
				finish()
				return
			}

			select {
			case <-outgoing.Context().Done():
				return
			case <-ticker.C:
			}
		}
	})

	return outgoing, func() {
		finish()

		if !stop() {
			<-done
		}
	}
}
