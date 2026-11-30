package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/idle"
)

type bootControl struct {
	BootID string   `json:"boot_id"`
	Token  [32]byte `json:"token"`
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

func (actor *host) establishReadiness(ctx context.Context, generation uint64, client *guestclient.Client, bootID string) error {
	actor.mu.Lock()
	if actor.closed || generation != actor.vm.Generation || !actor.vm.DesiredRunning || actor.power.suspended || actor.power.invalidate ||
		(actor.vm.GuestBootID != "" && actor.vm.GuestBootID != bootID) {
		actor.mu.Unlock()
		return errors.New("guest runtime identity changed")
	}

	binding, err := actor.bootControlLocked(ctx, bootID)
	effective, credentials := actor.effective, actor.credentialGeneration
	revision := actor.power.revision
	degraded := actor.caLoadReason != "" && actor.interceptor == nil
	actor.mu.Unlock()

	if err != nil {
		return err
	}

	if err := client.BindControl(ctx, bootID, binding.Token); err != nil {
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
		actor.effective != effective || actor.credentialGeneration != credentials || revision != actor.power.revision || actor.power.invalidate {
		return errors.New("guest readiness generation changed")
	}

	if degraded {
		if actor.caLoadReason == "" || actor.interceptor != nil {
			return errors.New("guest trust state changed")
		}
	} else if actor.certificateAuthority == nil ||
		actor.certificateAuthority.Status().Public.Generation != actor.vm.CAPublishedGeneration {
		return errors.New("guest trust generation changed")
	}

	actor.vm.GuestBootID = bootID

	actor.vm.Intent = ""
	if err := actor.daemon.vms.Write(ctx, actor.name, actor.vm); err != nil {
		return fmt.Errorf("persist ready guest identity: %w", err)
	}

	actor.control = binding
	actor.power.blocked = false
	actor.power.nextCheck = time.Now().Add(10 * time.Second)
	actor.admission.pause(false)

	if actor.idleState.Lifecycle != idle.LifecycleWaking {
		actor.ready.Store(true)
	}

	tracker := actor.admission.tracker()
	snapshot := tracker.Snapshot()
	tracker.SetComplete(snapshot.RuntimeEpoch, true, idle.ReasonNone)

	input := transitionEvent(idle.EventRuntimeReady, actor.idleState.TransitionID, true)
	input.RuntimeEpoch, input.Host, input.ConfigRevision = snapshot.RuntimeEpoch, tracker.Snapshot(), actor.idleState.ConfigRevision
	actor.idleEventLocked(input)

	return nil
}
