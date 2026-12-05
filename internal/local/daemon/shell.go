package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/local/unixpeer"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

var errShellExpired = fmt.Errorf("%w: shell session is not active", errNotFound)

type shellPeer struct {
	uid uint32
	pid int
}

type shellRuntime struct {
	bootID     string
	generation uint64
}

type shellSession struct {
	capability string
	peer       shellPeer
	actor      *host
	runtime    shellRuntime
	shell      *guestclient.Shell
	lifetime   context.Context // Canceled on primary stream teardown, independently of a resize request.
	cancel     context.CancelFunc
}

func (actor *host) shellRuntimeLocked() shellRuntime {
	if actor.closed || actor.lifecycle != api.HostStateRunning || !actor.vm.DesiredRunning || !actor.ready.Load() ||
		actor.control.BootID == "" || actor.control.BootID != actor.vm.GuestBootID {
		return shellRuntime{}
	}

	return shellRuntime{bootID: actor.control.BootID, generation: actor.vm.Generation}
}

// A nonempty runtime with ready=false can rejoin a new clock barrier before sending the guest hello.
func (actor *host) shellAdmissionLocked(
	authority uint64,
	tracker *idle.Tracker,
	pinned shellRuntime,
) (shellRuntime, bool) {
	current := actor.shellRuntimeLocked()
	if actor.adminEpoch.Load() != authority || current == (shellRuntime{}) || actor.admission.tracker() != tracker ||
		(pinned != (shellRuntime{}) && current != pinned) {
		return shellRuntime{}, false
	}

	if actor.readyForReleaseLocked(actor.readiness) {
		return current, true
	}

	if actor.readiness.bootID == current.bootID && actor.readiness.generation == current.generation &&
		(actor.power.blocked || actor.power.revision != actor.readiness.power) {
		return current, false
	}

	return shellRuntime{}, false
}

func watchShellPeer(ctx context.Context, conn *net.UnixConn, cancel context.CancelFunc) func() {
	watching, stop := context.WithCancel(ctx)

	done := make(chan struct{})
	go func() {
		defer close(done)

		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()

		for {
			select {
			case <-watching.Done():
				return
			case <-ticker.C:
				if closed, err := unixpeer.ReaderClosed(conn); closed || err != nil {
					cancel()
					return
				}
			}
		}
	}()

	return func() {
		stop()
		<-done
	}
}

func (actor *host) openShell(
	ctx context.Context,
	authority uint64,
	tracker *idle.Tracker,
	peer shellPeer,
	size guestapi.ShellResize,
	conn *net.UnixConn,
) (*shellSession, error) {
	waitCtx, stopWaiting := context.WithTimeoutCause(ctx, actor.daemon.stopTimeout+bootToReadyTimeout, errWakeTimeout)
	defer stopWaiting()

	var runtime shellRuntime

	for {
		if err := actor.wake(waitCtx, audit.Demand, authority); err != nil {
			return nil, shellAdmissionError(waitCtx, err)
		}

		actor.mu.Lock()
		if err := waitCtx.Err(); err != nil {
			actor.mu.Unlock()
			return nil, shellAdmissionError(waitCtx, err)
		}

		var ready bool

		runtime, ready = actor.shellAdmissionLocked(authority, tracker, runtime)
		if ready {
			break
		}

		actor.mu.Unlock()

		if runtime == (shellRuntime{}) {
			return nil, errWakeFailed
		}
	}

	// The barrier can open between peer probes. Recheck before sending the guest hello.
	if closed, err := unixpeer.ReaderClosed(conn); closed || err != nil {
		actor.mu.Unlock()
		return nil, context.Canceled
	}

	lifetime, cancel := context.WithCancel(ctx)
	stopHandshake := context.AfterFunc(waitCtx, cancel)
	shell, err := guestclient.New(actor.agentSocket()).OpenShell(lifetime, size)
	inTime := stopHandshake()
	actor.mu.Unlock()

	if !inTime && err == nil {
		_ = shell.Close()
		err = waitCtx.Err()
	}

	if err != nil {
		cancel()
		return nil, shellAdmissionError(waitCtx, fmt.Errorf("open guest shell: %w", err))
	}

	session := &shellSession{
		capability: rand.Text(), peer: peer, actor: actor, runtime: runtime,
		shell: shell, lifetime: lifetime, cancel: cancel,
	}
	actor.daemon.mu.Lock()
	actor.daemon.shells[session.capability] = session
	actor.daemon.mu.Unlock()

	return session, nil
}

func (session *shellSession) close() {
	session.cancel()
	daemon := session.actor.daemon
	daemon.mu.Lock()
	delete(daemon.shells, session.capability)
	daemon.mu.Unlock()

	_ = session.shell.Close()
}

func shellAdmissionError(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), errWakeTimeout) {
		return errWakeTimeout
	}

	if ctx.Err() != nil {
		return fmt.Errorf("wait for shell readiness: %w", ctx.Err())
	}

	return err
}

func (daemon *Daemon) resizeShell(ctx context.Context, peer shellPeer, params api.HostShellResizeRequest) error {
	if err := params.Validate(); err != nil {
		return invalidParams(err)
	}

	daemon.mu.Lock()
	session := daemon.shells[params.Capability]
	daemon.mu.Unlock()

	if session == nil || session.peer != peer {
		return errShellExpired
	}

	// The agent socket path is reused across boots. Pin the runtime through the bounded guest call.
	session.actor.mu.Lock()
	defer session.actor.mu.Unlock()

	if session.lifetime.Err() != nil || session.runtime != session.actor.shellRuntimeLocked() {
		return errShellExpired
	}

	resizeCtx, cancel := context.WithCancel(session.lifetime)
	defer cancel()

	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	err := session.shell.Resize(resizeCtx, guestapi.ShellResize{Rows: params.Rows, Columns: params.Columns})
	if err != nil {
		// Do not expose guest paths, session identifiers or teardown races on the control connection.
		return errShellExpired
	}

	return nil
}
