package daemon

import (
	"context"
	"crypto/rand"
	"fmt"

	"github.com/albertsko/sbxr/internal/host/guestclient"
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

func (actor *host) openShell(ctx context.Context, peer shellPeer, size guestapi.ShellResize) (*shellSession, error) {
	actor.mu.Lock()

	runtime := actor.shellRuntimeLocked()
	if runtime == (shellRuntime{}) {
		actor.mu.Unlock()
		return nil, errShellExpired
	}

	lifetime, cancel := context.WithCancel(ctx)
	shell, err := guestclient.New(actor.agentSocket()).OpenShell(lifetime, size)
	actor.mu.Unlock()

	if err != nil {
		cancel()
		return nil, fmt.Errorf("open guest shell: %w", err)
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
