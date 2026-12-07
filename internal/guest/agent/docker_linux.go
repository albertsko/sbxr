package agent

import (
	"context"
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

func (s *Server) dialDocker(ctx context.Context) (net.Conn, error) {
	if s.config.Workload == nil {
		return nil, errors.New("workload unavailable")
	}

	root, err := s.config.Workload.OpenRoot()
	if err != nil {
		return nil, fmt.Errorf("open Docker workload: %w", err)
	}

	defer func() { _ = root.Close() }()
	// IN_ROOT interprets absolute symlinks inside the pinned mount view, including /var/run -> /run.
	fd, err := unix.Openat2(int(root.Fd()), s.config.DockerSocket, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_CLOEXEC, Mode: 0, Resolve: unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return nil, fmt.Errorf("resolve workload Docker socket %s: %w", s.config.DockerSocket, err)
	}
	defer func() { _ = unix.Close(fd) }()

	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, fmt.Errorf("inspect workload Docker socket: %w", err)
	}

	if stat.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, errors.New("workload Docker path is not a Unix socket")
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		return nil, fmt.Errorf("dial workload Docker socket: %w", err)
	}

	return conn, nil
}
