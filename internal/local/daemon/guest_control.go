package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/network/link"
	"github.com/albertsko/sbxr/internal/local/idle"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
)

type bootControl struct {
	BootID string   `json:"boot_id"`
	Token  [32]byte `json:"token"`
}

// A stamp belongs to one completed guest clock and trust exchange.
type readinessStamp struct {
	bootID         string
	generation     uint64
	runtime        idle.RuntimeEpoch
	config         idle.ConfigRevision
	credentials    uint64
	policy         uint64
	power          uint64
	ca             uint64
	degradedReason string
}

func (actor *host) securityStampLocked() (readinessStamp, bool) {
	if actor.closed || actor.lifecycle != api.HostStateRunning || !actor.vm.DesiredRunning ||
		actor.effective == nil || actor.network == nil || actor.network.endpoint.State() != link.StateActive ||
		actor.power.suspended || actor.power.invalidate ||
		actor.vm.GuestBootID == "" || actor.vm.ControlToken == [32]byte{} {
		return readinessStamp{}, false
	}

	stamp := readinessStamp{
		bootID:         actor.vm.GuestBootID,
		generation:     actor.vm.Generation,
		runtime:        actor.admission.tracker().Snapshot().RuntimeEpoch,
		config:         actor.idleState.ConfigRevision,
		credentials:    actor.credentialGeneration,
		policy:         actor.egressGen,
		power:          actor.power.revision,
		ca:             actor.vm.CAPublishedGeneration,
		degradedReason: actor.caLoadReason,
	}
	if actor.caLoadReason != "" {
		return stamp, actor.interceptor == nil
	}

	if actor.certificateAuthority == nil {
		return readinessStamp{}, false
	}

	status := actor.certificateAuthority.Status()

	return stamp, stamp.ca != 0 && status.Public.Generation == stamp.ca &&
		(status.Phase == caPhaseActive || status.Phase == caPhaseCleanup)
}

func (actor *host) readyForReleaseLocked(stamp readinessStamp) bool {
	if actor.power.blocked || actor.control.BootID == "" || actor.control.BootID != actor.vm.GuestBootID ||
		actor.control.Token != actor.vm.ControlToken || stamp != actor.readiness {
		return false
	}

	current, valid := actor.securityStampLocked()

	return valid && current == stamp
}

// Persist the binding before asking the guest to bind it. A daemon crash at
// either side of that exchange must retry with the same key.
func (actor *host) bootControlLocked(ctx context.Context, bootID string) (bootControl, error) {
	if actor.vm.GuestBootID == bootID && actor.vm.ControlToken != [32]byte{} {
		return bootControl{BootID: bootID, Token: actor.vm.ControlToken}, nil
	}

	next := actor.vm
	next.GuestBootID = bootID

	next.ControlToken = guestclient.NewControlToken()
	if err := actor.daemon.vms.Write(ctx, actor.name, next); err != nil {
		return bootControl{}, fmt.Errorf("persist guest control binding: %w", err)
	}

	actor.vm = next

	return bootControl{BootID: bootID, Token: next.ControlToken}, nil
}

func guestReadyState(vm state.VM, bootID string) state.VM {
	vm.GuestBootID = bootID
	vm.Intent = ""
	vm.DataDiskInit = nil

	return vm
}

func (actor *host) persistGuestReadyLocked(ctx context.Context, bootID string) error {
	next := guestReadyState(actor.vm, bootID)
	if err := actor.daemon.vms.Write(ctx, actor.name, next); err != nil {
		return fmt.Errorf("persist ready guest identity: %w", err)
	}

	actor.vm = next

	return nil
}

func (actor *host) establishReadiness(
	ctx context.Context,
	generation uint64,
	client *guestclient.Client,
	bootID string,
) error {
	actor.mu.Lock()
	if actor.closed || generation != actor.vm.Generation || !actor.vm.DesiredRunning || actor.power.suspended ||
		actor.power.invalidate ||
		(actor.vm.GuestBootID != "" && actor.vm.GuestBootID != bootID) {
		actor.mu.Unlock()
		return errors.New("guest runtime identity changed")
	}

	binding, err := actor.bootControlLocked(ctx, bootID)
	effective, credentials := actor.effective, actor.credentialGeneration
	revision := actor.power.revision
	degraded := actor.caLoadReason != "" && actor.interceptor == nil
	authority := actor.certificateAuthority

	var public uint64
	if authority != nil {
		public = authority.Status().Public.Generation
	}
	actor.mu.Unlock()

	if err != nil {
		return err
	}

	capabilities, err := client.BindControlCapabilities(ctx, bootID, binding.Token)
	if err != nil {
		return fmt.Errorf("bind boot control: %w", err)
	}

	if err := client.SyncClock(ctx, bootID, binding.Token); err != nil {
		return fmt.Errorf("synchronize guest clock: %w", err)
	}

	if !degraded {
		if _, err := actor.publishTrust(ctx, client); err != nil {
			return err
		}
	}

	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.closed || actor.vm.Generation != generation || !actor.vm.DesiredRunning ||
		actor.effective != effective || actor.credentialGeneration != credentials || revision != actor.power.revision ||
		actor.power.invalidate || actor.certificateAuthority != authority {
		return errors.New("guest readiness generation changed")
	}

	if degraded {
		if actor.caLoadReason == "" || actor.interceptor != nil {
			return errors.New("guest trust state changed")
		}
	} else if actor.certificateAuthority == nil ||
		public != actor.vm.CAPublishedGeneration || actor.certificateAuthority.Status().Public.Generation != public {
		return errors.New("guest trust generation changed")
	}

	stamp, valid := actor.securityStampLocked()
	if !valid || stamp.bootID != bootID || actor.vm.ControlToken != binding.Token {
		return errors.New("guest readiness prerequisites changed")
	}

	if err := actor.persistGuestReadyLocked(ctx, bootID); err != nil {
		return err
	}

	actor.control = binding
	actor.dockerInputFrames = capabilities.DockerInputFrames
	actor.readiness = stamp
	actor.power.blocked = false
	actor.power.nextCheck = time.Now().Add(10 * time.Second)
	actor.admission.resume()

	if actor.idleState.Lifecycle != idle.LifecycleWaking {
		actor.ready.Store(true)
	}

	tracker := actor.admission.tracker()
	snapshot := tracker.Snapshot()
	tracker.SetComplete(snapshot.RuntimeEpoch, true, idle.ReasonNone)

	input := transitionEvent(idle.EventRuntimeReady, actor.idleState.TransitionID, true)
	input.RuntimeEpoch, input.Host, input.ConfigRevision =
		snapshot.RuntimeEpoch, tracker.Snapshot(), actor.idleState.ConfigRevision
	actor.idleEventLocked(input)

	return nil
}
