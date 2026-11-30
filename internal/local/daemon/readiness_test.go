package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/network/link"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func TestLiveRPCWaitsForUnpublishedCARotation(t *testing.T) {
	t.Parallel()
	actor := newReadinessHost(t)
	actor.ready.Store(true)

	if _, err := actor.certificateAuthority.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Join an outstanding wake so the request tests admission, not VM boot or trust publication.
	if _, _, err := actor.wakes.Join(time.Now(), 0); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	actor.mu.Lock()
	release, err := actor.admitLiveRPCLocked(ctx)
	actor.mu.Unlock()

	if release != nil || !errors.Is(err, context.Canceled) || !actor.admission.tracker().Snapshot().Counts.Empty() {
		t.Fatalf("unpublished CA admitted a live RPC or leaked demand: %v", err)
	}
}

func TestDockerReservationRejectsRecoveredWorker(t *testing.T) {
	t.Parallel()
	actor := newReadinessHost(t)
	actor.daemon = newUnservedTestDaemon(t)

	dial, release := actor.reserveDocker()
	if release == nil {
		t.Fatal("ready worker refused reservation")
	}
	defer release()

	// Recovery retires demand and publishes a new boot without changing administrative authority.
	actor.admission.retire()
	actor.vm.Generation++
	actor.vm.GuestBootID = "recovered-worker"
	actor.control.BootID = actor.vm.GuestBootID
	actor.readiness, _ = actor.securityStampLocked()
	actor.ready.Store(true)

	if !actor.readyForReleaseLocked(actor.readiness) {
		t.Fatal("replacement is not ready")
	}

	conn, err := dial(t.Context())
	if conn != nil {
		_ = conn.Close()
	}

	if !errors.Is(err, errWakeFailed) {
		t.Fatalf("delayed reservation reached replacement: %v", err)
	}
}

func TestLiveRPCAllowsVerifiedDegradedCA(t *testing.T) {
	t.Parallel()
	actor := newReadinessHost(t)
	actor.caLoadReason = "state_unavailable"
	actor.ready.Store(true)

	stamp, valid := actor.securityStampLocked()
	if !valid || actor.interceptor != nil {
		t.Fatal("degraded CA must keep interception closed")
	}

	actor.readiness = stamp

	actor.mu.Lock()
	release, err := actor.admitLiveRPCLocked(t.Context())
	actor.mu.Unlock()

	if err != nil {
		t.Fatal(err)
	}

	release()
}

// Exercise the same comparison made after bootToReady releases the host lock
// and again before publishing the shared wake result.
func TestWakeRejectsChangedReadiness(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(*host)
	}{
		{"config", func(actor *host) { actor.idleState.ConfigRevision++ }},
		{"policy", func(actor *host) { actor.egressGen++ }},
		{"credentials", func(actor *host) { actor.credentialGeneration++ }},
		{"unpublished trust", func(actor *host) { actor.vm.CAPublishedGeneration = 0 }},
		{"unavailable CA", func(actor *host) { actor.certificateAuthority = nil }},
		{"suspend", func(actor *host) { actor.power.suspended = true }},
		{"missed resume", func(actor *host) { actor.power.revision++ }},
		{"clock failure", func(actor *host) { actor.power.blocked = true }},
		{"runtime", func(actor *host) { actor.vm.Generation++ }},
		{"admission epoch", func(actor *host) { actor.admission.retire() }},
		{"boot identity", func(actor *host) { actor.vm.GuestBootID = "other" }},
		{"binding", func(actor *host) { actor.vm.ControlToken = guestclient.NewControlToken() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			actor := newReadinessHost(t)
			stamp := actor.readiness
			tt.change(actor)

			if actor.readyForReleaseLocked(stamp) {
				t.Fatal("stale readiness released a waiter")
			}
		})
	}
}

func TestWakeRejectsUnacknowledgedCARotation(t *testing.T) {
	t.Parallel()
	actor := newReadinessHost(t)
	old := actor.readiness

	public, err := actor.certificateAuthority.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if actor.readyForReleaseLocked(old) {
		t.Fatal("pending CA rotation admitted the old readiness result")
	}

	if err := actor.certificateAuthority.MarkPublished(t.Context(), public.Generation); err != nil {
		t.Fatal(err)
	}

	actor.vm.CAPublishedGeneration = public.Generation

	stamp, ok := actor.securityStampLocked()
	if !ok || stamp == old {
		t.Fatal("published CA did not advance the required readiness generation")
	}

	actor.readiness = stamp
	if actor.readyForReleaseLocked(old) || !actor.readyForReleaseLocked(stamp) {
		t.Fatal("an old wake publication crossed a new CA generation")
	}
}

func TestReadinessIgnoresUnchangedReload(t *testing.T) {
	t.Parallel()
	actor := newReadinessHost(t)
	old := actor.readiness
	reload := *actor.effective
	actor.commitConfigLocked(reload, actor.egressPolicy, actor.egressGen, false, false, nil, false)

	if !actor.readyForReleaseLocked(old) {
		t.Fatal("unchanged periodic reload invalidated a readiness proof")
	}

	reload.IdleTimeout.Value = "1m"
	actor.commitConfigLocked(reload, actor.egressPolicy, actor.egressGen, false, false, nil, false)

	if actor.readyForReleaseLocked(old) {
		t.Fatal("a committed config change accepted the old readiness proof")
	}
}

func newReadinessHost(t *testing.T) *host {
	t.Helper()
	repo := state.NewVMs(t.TempDir())

	paths, err := repo.EnsureHost(t.Context(), "ready")
	if err != nil {
		t.Fatal(err)
	}

	manager, err := newCAManager(paths, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = manager.Close() })

	public, err := manager.Provision(t.Context(), "file")
	if err != nil {
		t.Fatal(err)
	}

	endpoint, err := link.New(link.Options{LinkAddress: link.GatewayMAC})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(endpoint.Close)

	network, peer, err := socketPair()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = network.Close(); _ = peer.Close() })

	if err := endpoint.AttachDescriptor(network); err != nil {
		t.Fatal(err)
	}

	if err := endpoint.SetState(link.StateActive); err != nil {
		t.Fatal(err)
	}

	control := bootControl{BootID: "boot", Token: guestclient.NewControlToken()}
	actor := &host{
		effective: &config.EffectiveHost{}, certificateAuthority: manager, network: &networkRuntime{endpoint: endpoint},
		lifecycle: api.HostStateRunning, control: control, vm: state.VM{
			GuestBootID: control.BootID, ControlToken: control.Token,
			DesiredRunning: true, Generation: 1, CAPublishedGeneration: public.Generation,
		},
	}

	stamp, ok := actor.securityStampLocked()
	if !ok {
		t.Fatal("valid ready runtime rejected")
	}

	actor.readiness = stamp
	if !actor.readyForReleaseLocked(stamp) {
		t.Fatal("valid readiness publication rejected")
	}

	return actor
}
