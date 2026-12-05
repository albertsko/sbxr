package daemon

import (
	"encoding/json/v2"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

// Exercise the guestclient's real framed RPC cap as well as the lifecycle log reader.
func TestSlowPrepareWireAuditAndSupersededAttempt(t *testing.T) {
	t.Parallel()

	service := newUnservedTestDaemon(t)

	log, err := audit.Open(t.TempDir(), audit.Options{})
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = log.Close() }()

	service.audit = log

	actor := &host{daemon: service, name: testHostName, ctx: t.Context(), logger: service.logger}
	if err := os.MkdirAll(filepath.Dir(actor.agentSocket()), 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", actor.agentSocket())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	if err := listener.(*net.UnixListener).SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	candidate := idle.PrepareRequest{
		TransitionID:  7,
		RuntimeEpoch:  5,
		BootID:        "wire-boot",
		ObserverEpoch: 2,
		GuestSequence: 3,
	}
	binding := bootControl{BootID: candidate.BootID, Token: guestclient.NewControlToken()}

	done := make(chan struct{})
	go func() {
		defer close(done)

		actor.prepareStop(candidate, binding, idle.NewTracker())
	}()

	var original guestapi.IdleStopRequest

	for _, method := range []guestapi.Method{guestapi.MethodPrepareIdleStop, guestapi.MethodAbortIdleStop} {
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}

		func() {
			defer func() { _ = conn.Close() }()

			if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}

			var hello guestapi.Hello
			if err := guestapi.ReadFrame(conn, &hello); err != nil {
				t.Fatal(err)
			}

			var req guestapi.Request
			if err := guestapi.ReadFrame(conn, &req); err != nil {
				t.Fatal(err)
			}

			var p guestapi.IdleStopRequest
			if err := json.Unmarshal(req.Params, &p); err != nil || req.Method != method || len(p.Fence) != 64 {
				t.Fatalf("unexpected idle request: method=%v err=%v", req.Method, err)
			}

			if method == guestapi.MethodPrepareIdleStop {
				original = p

				time.Sleep(1100 * time.Millisecond)
			} else if p != original {
				t.Fatal("stale host candidate did not abort its own fence")
			}

			result, err := json.Marshal(guestapi.IdleStopResponse{IdleIdentity: p.IdleIdentity, Fence: p.Fence})
			if err != nil {
				t.Fatal(err)
			}

			if err := guestapi.WriteFrame(conn, guestapi.Response{ID: req.ID, Result: result}); err != nil {
				t.Fatal(err)
			}
		}()
	}

	<-done

	events, _, err := log.Query(t.Context(), audit.Filter{}, 0, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("read prepare/abort audit: count=%d err=%v", len(events), err)
	}

	if events[0].Kind != string(audit.IdleStopStarted) || events[0].DurationMS < 1000 ||
		events[1].Kind != string(audit.IdleStopFailed) ||
		events[0].Attempt != uint64(candidate.TransitionID) ||
		events[1].Attempt != events[0].Attempt ||
		actor.vm.TransitionID != 0 {
		t.Fatal("wrong audit duration, attempt ordering or stale stop intent")
	}
}
