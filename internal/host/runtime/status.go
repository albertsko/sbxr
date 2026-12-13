package runtime

import (
	"context"
	"net"
	"os"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
)

func DockerPath(state, name string) string {
	return endpoint(endpointDir(state), name) + ".docker"
}

// Inspect asks the owner directly and never triggers a start.
func Inspect(ctx context.Context, state, name string) (string, bool, bool) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	var d net.Dialer

	conn, err := d.DialContext(ctx, "unix", endpoint(endpointDir(state), name))
	if err != nil {
		return "unknown", false, false
	}

	defer func() { _ = conn.Close() }()

	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)

	var request proto.Request

	request.Op = proto.OpStatus

	res, err := exchange(conn, request)
	if err != nil || res.Workload == "" {
		return "unknown", false, false
	}

	info, err := os.Lstat(DockerPath(state, name))

	return res.Workload, res.Docker && err == nil && info.Mode()&os.ModeSocket != 0, res.SSH
}
