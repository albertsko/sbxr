package guest

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http/httputil"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
)

func docker(conn io.ReadWriteCloser) {
	defer func() { _ = conn.Close() }()

	var dialer net.Dialer

	dialer.Timeout = 2 * time.Second

	service, err := dialer.DialContext(context.Background(), "unix", "/var/run/docker.sock")
	if err != nil {
		var res proto.Response

		res.Error = err.Error()
		_ = json.NewEncoder(conn).Encode(res)

		return
	}

	defer func() { _ = service.Close() }()

	socket, ok := service.(*net.UnixConn)
	if !ok || json.NewEncoder(conn).Encode(proto.Response{}) != nil {
		return
	}

	// Each direction ends independently. The vsock itself stays open for replies.
	done := make(chan struct{})

	go func() {
		defer func() { _ = socket.Close() }()

		_, err := io.Copy(socket, httputil.NewChunkedReader(conn))

		close(done)

		if err != nil || socket.CloseWrite() != nil {
			return
		}

		// If the owner disconnects while Docker is idle, stop reading Docker.
		var extra [1]byte

		_, _ = conn.Read(extra[:])
	}()

	out := httputil.NewChunkedWriter(conn)
	if _, err := io.Copy(out, service); err != nil || out.Close() != nil {
		return
	}

	<-done
}
