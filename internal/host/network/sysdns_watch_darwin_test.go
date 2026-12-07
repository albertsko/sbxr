package network

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

func TestDarwinRouteBurst(t *testing.T) {
	t.Parallel()

	queue, err := unix.Kqueue()
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = unix.Close(queue) }()

	sockets, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = unix.Close(sockets[0]); _ = unix.Close(sockets[1]) }()

	for _, fd := range sockets {
		if err := unix.SetNonblock(fd, true); err != nil {
			t.Fatal(err)
		}

		if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_SNDBUF, 1<<20); err != nil {
			t.Fatal(err)
		}

		if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 1<<20); err != nil {
			t.Fatal(err)
		}
	}

	event := unix.Kevent_t{}
	unix.SetKevent(&event, sockets[0], unix.EVFILT_READ, unix.EV_ADD)

	if _, err := unix.Kevent(queue, []unix.Kevent_t{event}, nil, nil); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()

	var files []int
	defer func() {
		for _, fd := range files {
			_ = unix.Close(fd)
		}
	}()

	if err := watchResolverFiles(queue, dir, &files); err != nil {
		t.Fatal(err)
	}

	for i := range 129 {
		kind := unix.RTM_GET
		if i == 128 {
			kind = unix.RTM_CHANGE
		}

		message := &route.RouteMessage{Version: unix.RTM_VERSION, Type: kind, Seq: i + 1}

		wire, err := message.Marshal()
		if err != nil {
			t.Fatal(err)
		}

		if _, err := unix.Write(sockets[1], wire); err != nil {
			t.Fatal(err)
		}
	}

	file := filepath.Join(dir, "burst.example")
	if err := os.WriteFile(file, []byte("nameserver 127.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	changed, err := pollDNSChanges(t.Context(), queue, sockets[0], dir, &files)
	if err != nil {
		t.Fatal(err)
	}

	if !changed {
		t.Fatal("route change behind 128 query replies was not delivered in one pass")
	}

	if _, err := unix.Read(sockets[0], make([]byte, 8192)); err != unix.EAGAIN {
		t.Fatalf("route socket was not drained: %v", err)
	}

	if err := os.WriteFile(file, []byte("nameserver 127.0.0.2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	changed, err = pollDNSChanges(t.Context(), queue, sockets[0], dir, &files)
	if err != nil || !changed {
		t.Fatalf("file event after burst: changed=%v err=%v", changed, err)
	}
}

func TestDarwinRouteWatchNonblocking(t *testing.T) {
	t.Parallel()

	queue, err := unix.Kqueue()
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = unix.Close(queue) }()

	fd, err := watchDNSRoutes(queue)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = unix.Close(fd) }()

	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}

	if flags&unix.O_NONBLOCK == 0 {
		t.Fatal("route watch socket is blocking")
	}
}

func TestDarwinRouteDrainCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// The cancelled drain must return before accessing even an invalid descriptor.
	if _, err := drainDNSRoutes(ctx, -1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled route drain: %v", err)
	}

	if _, err := pollDNSChanges(ctx, -1, -1, "", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled event drain: %v", err)
	}
}
