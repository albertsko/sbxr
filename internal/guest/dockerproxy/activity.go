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
}

func newObserver() *activityObserver {
	var id [8]byte
	rand.Read(id[:])

	return &activityObserver{
		gate: proxyGate{}, bootDir: "", provenance: "public_history_unavailable", mu: sync.Mutex{}, epoch: binary.BigEndian.Uint64(id[:]) | 1, sequence: 1,
		clients: make(map[net.Conn]struct{}), feed: false, attach: 0, sessions: 0,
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

func (o *activityObserver) admitRequest(r *http.Request) {
	if publicReadOnly(r) || engineObservedRequest(r) {
		return
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	if o.provenance == "" {
		o.provenance = "public_admission_unclassified"
		o.sequence++
	}
}

// The engine inventory follows these operations even when the submitting client disconnects.
func engineObservedRequest(r *http.Request) bool {
	if r.URL.RawPath != "" || r.URL.Opaque != "" {
		return false
	}

	_, route, ok := splitAPIVersion(r.URL.Path)
	if !ok {
		return false
	}

	switch route {
	case "/build", "/session", "/grpc":
		return r.Method == http.MethodPost
	case "/events", "/system/df", "/images/json", "/networks", "/volumes", "/containers/json":
		return r.Method == http.MethodGet
	}

	return strings.HasPrefix(route, "/containers/") || strings.HasPrefix(route, "/exec/") ||
		(r.Method == http.MethodGet && strings.HasPrefix(route, "/images/"))
}

// Only exact metadata reads cannot transfer work to the engine that outlives their client.
func publicReadOnly(r *http.Request) bool {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || r.URL.RawPath != "" || r.URL.Opaque != "" ||
		r.URL.RawQuery != "" || r.Header.Get("Upgrade") != "" {
		return false
	}

	path := r.URL.Path
	if path != "/version" {
		_, route, ok := splitAPIVersion(path)
		if !ok {
			return false
		}

		path = route
	}

	switch path {
	case "/version", "/_ping", engineInfoPath, containerListPath:
		return true
	default:
		return false
	}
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
		// A public arrival invalidates preparation before admitting the client.
		o.gate = proxyGate{}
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

	result.Reason = o.provenance
	if !o.feed {
		result.Reason = reasonEventFeedUnavailable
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

	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	if request.Method == guestapi.MethodAbortIdleStop {
		accepted := proxy.activity.transition(request, guestapi.GuestActivity{})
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

	if request.Method == "" {
		_ = guestapi.WriteFrame(conn, observation)
		return
	}

	accepted := proxy.activity.transition(request, observation)
	_ = guestapi.WriteFrame(conn, guestapi.ProxyGateResponse{Accepted: accepted})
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
