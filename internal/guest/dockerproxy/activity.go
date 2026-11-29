package dockerproxy

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

type activityObserver struct {
	mu       sync.Mutex
	epoch    uint64
	sequence uint64
	clients  map[net.Conn]struct{}
	feed     bool
	attach   uint32
	sessions uint32
}

func newObserver() *activityObserver {
	var id [8]byte
	rand.Read(id[:])

	return &activityObserver{
		mu: sync.Mutex{}, epoch: binary.BigEndian.Uint64(id[:]) | 1, sequence: 1,
		clients: make(map[net.Conn]struct{}), feed: false, attach: 0, sessions: 0,
	}
}

func (o *activityObserver) event() {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.sequence++
}

func (o *activityObserver) feedState(up bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.feed = up
	if !up {
		o.epoch += 2
		o.sequence++
	}
}

func (o *activityObserver) connection(conn net.Conn, state http.ConnState) {
	o.mu.Lock()
	defer o.mu.Unlock()

	switch state {
	case http.StateNew:
		o.clients[conn] = struct{}{}
		o.sequence++
	case http.StateClosed:
		if _, found := o.clients[conn]; found {
			delete(o.clients, conn)
			o.sequence++
		}
	case http.StateActive, http.StateIdle, http.StateHijacked:
		// Hijacked connections remain counted until their tunnel closes.
	}
}

func (o *activityObserver) snapshot() guestapi.GuestActivity {
	o.mu.Lock()
	defer o.mu.Unlock()

	var result guestapi.GuestActivity

	result.Version = guestapi.ActivityVersion
	result.ObserverEpoch = o.epoch
	result.Sequence = o.sequence

	result.Reason = guestapi.ActivityIncomplete
	if !o.feed {
		result.Reason = "event_feed_unavailable"
	}

	result.Counts.Connections = uint32(min(uint64(len(o.clients)), math.MaxUint32))
	result.Counts.Attach = o.attach
	result.Counts.BuildKitSessions = o.sessions

	return result
}

func (o *activityObserver) trackStream(request *http.Request) func() {
	_, route, ok := splitAPIVersion(request.URL.Path)
	if !ok {
		return nil
	}

	var count *uint32

	switch {
	case route == "/session" || route == "/grpc":
		count = &o.sessions
	case strings.HasPrefix(route, "/containers/") && (strings.HasSuffix(route, "/attach") || strings.HasSuffix(route, "/attach/ws")):
		count = &o.attach
	default:
		return nil
	}

	o.mu.Lock()
	*count++
	o.sequence++
	o.mu.Unlock()

	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()

		*count--
		o.sequence++
	}
}

// serveObservation exposes read-only observations on the private agent/proxy IPC socket.
func (proxy *Proxy) serveObservation(ctx context.Context) error {
	path := filepath.Join(filepath.Dir(proxy.dockerSocket), "activity.sock")

	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("private activity socket path already exists")
		}

		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove stale activity socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect activity socket: %w", err)
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return fmt.Errorf("listen for guest activity: %w", err)
	}
	defer func() { _ = listener.Close() }()

	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("protect activity socket: %w", err)
	}

	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()

	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			return fmt.Errorf("accept guest activity request: %w", err)
		}

		proxy.writeObservation(ctx, conn)
	}
}

func (proxy *Proxy) writeObservation(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()

	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		return
	}

	var request struct{}
	if err := guestapi.ReadFrame(conn, &request); err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	observation := proxy.activity.snapshot()
	if observation.Reason == guestapi.ActivityIncomplete {
		containers, execs, err := proxy.executionInventory(ctx)
		if err == nil {
			observation.Counts.Containers = containers
			observation.Counts.Exec = execs
		} else {
			observation.Reason = "engine_inventory_unavailable"
		}

		if active, err := proxy.activeSolves(ctx); err == nil {
			observation.Counts.Builds = active
		} else {
			observation.Reason = "build_history_unavailable"
		}
	}

	after := proxy.activity.snapshot()
	if after.ObserverEpoch != observation.ObserverEpoch || after.Sequence != observation.Sequence {
		observation = after
		observation.Reason = "inventory_changed"
	}

	_ = guestapi.WriteFrame(conn, observation)
}
