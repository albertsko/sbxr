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

const reasonEventFeedUnavailable = "event_feed_unavailable"

type activityObserver struct {
	gate       proxyGate
	bootDir    string
	provenance string
	mu         sync.Mutex
	epoch      uint64
	sequence   uint64
	clients    map[net.Conn]struct{}
	feed       bool
	attach     uint32
	sessions   uint32
	requests   uint64
	unknown    uint64
}

func newObserver() *activityObserver {
	var id [8]byte
	rand.Read(id[:])

	return &activityObserver{
		gate:       proxyGate{},
		bootDir:    "",
		provenance: "public_history_unavailable",
		mu:         sync.Mutex{},
		epoch:      binary.BigEndian.Uint64(id[:]) | 1,
		sequence:   1,
		clients:    make(map[net.Conn]struct{}),
		feed:       false,
		attach:     0,
		sessions:   0,
		requests:   0,
		unknown:    0,
	}
}

// beginAdmission runs before serving any public listener. /run is fresh per boot, not per service restart.
func (o *activityObserver) beginAdmission(dir string) error {
	o.bootDir = dir

	_, err := os.Lstat(filepath.Join(dir, "idle-committed"))
	if err == nil {
		return errors.New("public admission was committed closed for this boot")
	}

	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect committed admission: %w", err)
	}

	// A restarted observer cannot reconstruct what its predecessor forwarded before disconnect.
	if err := os.Mkdir(filepath.Join(dir, "idle-observer-started"), 0o700); err == nil {
		o.provenance = ""
	} else if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("record observer startup before admission: %w", err)
	}

	return nil
}

func (o *activityObserver) event() {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.feed = true
	o.sequence++
}

func (o *activityObserver) replayMutations(changes uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.sequence += changes
}

func (o *activityObserver) replayDisconnected() {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.feed {
		o.feed = false
		o.epoch += 2
		o.sequence++
	}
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
		if o.gate.committed {
			_ = conn.Close()
			return
		}

		o.clients[conn] = struct{}{}
	case http.StateClosed:
		delete(o.clients, conn)
	case http.StateActive, http.StateIdle, http.StateHijacked:
		// Hijacked connections remain counted until their tunnel closes.
	}
}

// acceptedConnections is a diagnostics gauge, not an input to the idle fence.
func (o *activityObserver) acceptedConnections() int {
	o.mu.Lock()
	defer o.mu.Unlock()

	return len(o.clients)
}

func (o *activityObserver) snapshot() guestapi.GuestActivity {
	o.mu.Lock()
	defer o.mu.Unlock()

	var result guestapi.GuestActivity

	result.Version = guestapi.ActivityVersion
	result.ObserverEpoch = o.epoch
	result.Sequence = o.sequence

	result.Reason = o.provenance
	if result.Reason == "" && o.unknown != 0 {
		result.Reason = "public_admission_unclassified"
	}

	if !o.feed {
		result.Reason = reasonEventFeedUnavailable
	}

	result.Counts.Connections = uint32(min(o.requests, math.MaxUint32))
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
	case strings.HasPrefix(route, "/containers/") &&
		(strings.HasSuffix(route, "/attach") || strings.HasSuffix(route, "/attach/ws")):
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

// serveObservation exposes the public admission owner's observation and gate on private IPC.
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

	var request guestapi.ProxyGateRequest
	if err := guestapi.ReadFrame(conn, &request); err != nil {
		return
	}

	budget := observationBudget(request.Method)
	if err := conn.SetDeadline(time.Now().Add(budget)); err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	if request.Method == guestapi.MethodAbortIdleStop {
		accepted := proxy.activity.transition(request, guestapi.GuestActivity{})
		_ = guestapi.WriteFrame(conn, guestapi.ProxyGateResponse{Accepted: accepted})

		return
	}

	if request.Method == guestapi.ProxyReserveIdle {
		accepted := proxy.activity.reserve(request.Fence)
		_ = guestapi.WriteFrame(conn, guestapi.ProxyGateResponse{Accepted: accepted})

		return
	}

	if request.Method == guestapi.MethodPrepareIdleStop || request.Method == guestapi.MethodCommitIdleStop {
		// The reserved observation already reconciled engine inventory. Drain
		// its replay cursor once more before the final atomic sequence check.
		err := proxy.replay.check(ctx, proxy.activity)
		a := proxy.activity.snapshot()
		a.Complete = err == nil && a.Reason == ""
		accepted := proxy.activity.transition(request, a)
		_ = guestapi.WriteFrame(conn, guestapi.ProxyGateResponse{Accepted: accepted})

		return
	}

	observation := proxy.replay.beginObservation(ctx, proxy.activity)
	if observation.Reason != reasonEventFeedUnavailable {
		containers, execs, err := proxy.executionInventory(ctx)
		if err == nil {
			observation.Counts.Containers = containers
			observation.Counts.Exec = execs
		} else {
			observation.Reason = "engine_inventory_unavailable"
		}
	}

	active, historyErr := proxy.activeSolves(ctx)
	recordBuildHistory(&observation, active, historyErr)
	observation = proxy.replay.finishObservation(ctx, proxy.activity, observation)

	if request.Method != "" {
		if (request.Method != guestapi.ProxyInspectPrepare && request.Method != guestapi.ProxyInspectCommit) ||
			!proxy.activity.recordProof(request, observation) {
			if observation.Reason == "" && observation.Counts == (guestapi.GuestCounts{}) {
				observation.Complete = false
				observation.Reason = "reservation_changed"
			}
		}
	}

	_ = guestapi.WriteFrame(conn, observation)
}

func observationBudget(method string) time.Duration {
	switch method {
	case guestapi.ProxyInspectPrepare, guestapi.MethodPrepareIdleStop:
		return guestapi.IdlePrepareTimeout
	case guestapi.ProxyInspectCommit, guestapi.MethodCommitIdleStop:
		return guestapi.IdleFenceLifetime
	default:
		return time.Second
	}
}

func (o *activityObserver) finishInventory(observation guestapi.GuestActivity) guestapi.GuestActivity {
	after := o.snapshot()
	if after.ObserverEpoch != observation.ObserverEpoch || after.Sequence != observation.Sequence {
		after.Reason = "inventory_changed"
		return after
	}
	// Complete on this private IPC response only covers work admitted by the public proxy.
	observation.Complete = observation.Reason == ""

	return observation
}
