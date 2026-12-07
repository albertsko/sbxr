package network

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

type dnsWatchFixture struct {
	queue     int
	routeFD   int
	writer    int
	directory string
	files     []int
}

func newDNSWatchFixture(t *testing.T) *dnsWatchFixture {
	t.Helper()

	queue, err := unix.Kqueue()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = unix.Close(queue) })

	sockets, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = unix.Close(sockets[0]); _ = unix.Close(sockets[1]) })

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

	fixture := &dnsWatchFixture{queue: queue, routeFD: sockets[0], writer: sockets[1], directory: t.TempDir()}
	t.Cleanup(func() {
		for _, fd := range fixture.files {
			_ = unix.Close(fd)
		}
	})

	if err := watchResolverFiles(queue, fixture.directory, &fixture.files); err != nil {
		t.Fatal(err)
	}

	return fixture
}

func (f *dnsWatchFixture) send(t *testing.T, kind int) {
	t.Helper()

	message := &route.RouteMessage{Version: unix.RTM_VERSION, Type: kind}

	wire, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := unix.Write(f.writer, wire); err != nil {
		t.Fatal(err)
	}
}

func (f *dnsWatchFixture) poll(ctx context.Context, read func(int, []byte) (int, error)) (bool, bool, error) {
	return pollDNSChanges(ctx, f.queue, f.routeFD, f.directory, &f.files, read)
}

func waitDNSFixture(ctx context.Context, delay float64) error {
	select {
	case <-ctx.Done():
	case <-time.After(time.Duration(delay * float64(time.Second))):
	}

	return nil
}

// Peeking keeps the real socket readable without scheduler-dependent producer gaps.
func peekDNSRoute(fd int, buffer []byte) (int, error) {
	n, _, err := unix.Recvfrom(fd, buffer, unix.MSG_PEEK)
	if err != nil {
		return n, fmt.Errorf("peek route fixture: %w", err)
	}

	return n, nil
}

func TestDarwinRouteBurst(t *testing.T) {
	t.Parallel()

	fixture := newDNSWatchFixture(t)
	for range 128 {
		fixture.send(t, unix.RTM_GET)
	}

	fixture.send(t, unix.RTM_CHANGE)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	callbacks := 0
	waits := 0

	err := runDNSWatch(ctx, func(delay float64) error {
		if waits > 0 && delay != 0 {
			return fmt.Errorf("pending route work delayed by %g seconds", delay)
		}

		waits++

		return waitDNSFixture(ctx, delay)
	},
		func() (bool, bool, error) { return fixture.poll(ctx, unix.Read) }, nil, func() {
			callbacks++
			if callbacks == 2 {
				cancel()
			}
		})
	if err != nil {
		t.Fatal(err)
	}

	if callbacks != 2 || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf(
			"route-only burst did not deliver callback before deadline: callbacks=%d context=%v",
			callbacks,
			ctx.Err(),
		)
	}

	if _, err := unix.Read(fixture.routeFD, make([]byte, 8192)); err != unix.EAGAIN {
		t.Fatalf("burst remains after final change: %v", err)
	}
	// Only after the route-only assertion do file events enter the queue.
	file := filepath.Join(fixture.directory, "burst.example")
	if err := os.WriteFile(file, []byte("nameserver 127.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	changed, _, err := fixture.poll(t.Context(), unix.Read)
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
	if _, _, err := drainDNSRoutes(ctx, -1, unix.Read); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled route drain: %v", err)
	}

	if _, _, err := pollDNSChanges(ctx, -1, -1, "", nil, unix.Read); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled event drain: %v", err)
	}
}

func TestDarwinContinuousRouteDrain(t *testing.T) {
	t.Parallel()
	fixture := newDNSWatchFixture(t)
	fixture.send(t, unix.RTM_CHANGE)

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	changed, more, err := drainDNSRoutes(ctx, fixture.routeFD, peekDNSRoute)
	if err != nil || !changed || !more {
		t.Fatalf("continuous route stream postponed change delivery: changed=%v more=%v err=%v", changed, more, err)
	}
}

func TestDarwinContinuousEventPass(t *testing.T) {
	t.Parallel()
	fixture := newDNSWatchFixture(t)
	fixture.send(t, unix.RTM_GET)

	file := filepath.Join(fixture.directory, "continuous.example")
	if err := os.WriteFile(file, []byte("nameserver 127.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	changed, more, err := fixture.poll(ctx, peekDNSRoute)
	if err != nil || !changed || !more {
		t.Fatalf("continuous events postponed file refresh: changed=%v more=%v err=%v", changed, more, err)
	}

	if len(fixture.files) != 3 {
		t.Fatalf("new resolver file was not watched: %d watches", len(fixture.files))
	}
}

func TestDarwinContinuousNotifications(t *testing.T) {
	t.Parallel()
	fixture := newDNSWatchFixture(t)
	fixture.send(t, unix.RTM_CHANGE)
	fixture.send(t, unix.RTM_GET)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	first := true
	read := func(fd int, buffer []byte) (int, error) {
		if first {
			first = false
			return unix.Read(fd, buffer)
		}

		return peekDNSRoute(fd, buffer)
	}
	callbacks := 0
	file := filepath.Join(fixture.directory, "continuous.example")

	err := runDNSWatch(ctx, func(delay float64) error { return waitDNSFixture(ctx, delay) },
		func() (bool, bool, error) { return fixture.poll(ctx, read) }, nil, func() {
			callbacks++
			switch callbacks {
			case 2, 3:
				text := fmt.Sprintf("nameserver 127.0.0.%d\n", callbacks)
				if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
					t.Error(err)
					cancel()
				}
			case 4:
				cancel()
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	// After the one route change, only file creation and editing can trigger callbacks.
	if callbacks != 4 || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf(
			"continuous queries blocked file events or cancellation: callbacks=%d context=%v",
			callbacks,
			ctx.Err(),
		)
	}
}
