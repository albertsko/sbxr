package daemon

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/idle"
)

type bootControl struct {
	BootID string   `json:"boot_id"`
	Token  [32]byte `json:"token"`
}

// Persist the binding before asking the guest to bind it. A daemon crash at
// either side of that exchange must retry with the same key.
func (actor *host) bootControlLocked(bootID string) (bootControl, error) {
	path := filepath.Join(actor.paths.Dir, "guest-control.json")
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return bootControl{}, fmt.Errorf("read guest control binding: %w", err)
	}
	if err == nil {
		var saved bootControl
		if err := json.Unmarshal(bytes.TrimSpace(data), &saved); err != nil || saved.Token == [32]byte{} {
			return bootControl{}, errors.New("invalid saved guest control binding")
		}
		if saved.BootID == bootID {
			return saved, nil
		}
	}
	binding := bootControl{BootID: bootID, Token: guestclient.NewControlToken()}
	data, err = json.Marshal(binding)
	if err != nil {
		return bootControl{}, errors.New("encode guest control binding")
	}
	if err := writePrivateFile(path, data); err != nil {
		return bootControl{}, err
	}
	return binding, nil
}

func (actor *host) establishReadiness(ctx context.Context, generation uint64, client *guestclient.Client, bootID string) error {
	actor.mu.Lock()
	if actor.closed || generation != actor.vm.Generation || !actor.vm.DesiredRunning ||
		(actor.vm.GuestBootID != "" && actor.vm.GuestBootID != bootID) {
		actor.mu.Unlock()
		return errors.New("guest runtime identity changed")
	}
	binding, err := actor.bootControlLocked(bootID)
	effective, credentials := actor.effective, actor.credentialGeneration
	degraded := actor.caLoadReason != "" && actor.interceptor == nil
	actor.mu.Unlock()
	if err != nil {
		return err
	}
	if err := client.BindControl(ctx, bootID, binding.Token); err != nil {
		return err
	}
	if err := client.SyncClock(ctx, bootID, binding.Token); err != nil {
		return err
	}
	if !degraded {
		if _, err := actor.publishTrust(ctx, client); err != nil {
			return err
		}
	}

	actor.mu.Lock()
	defer actor.mu.Unlock()
	if actor.closed || actor.vm.Generation != generation || !actor.vm.DesiredRunning ||
		actor.effective != effective || actor.credentialGeneration != credentials {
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
	if err := actor.daemon.vms.Write(ctx, actor.name, actor.vm); err != nil {
		return fmt.Errorf("persist ready guest identity: %w", err)
	}
	actor.control = binding
	tracker := actor.admission.tracker()
	snapshot := tracker.Snapshot()
	tracker.SetComplete(snapshot.RuntimeEpoch, true, idle.ReasonNone)
	actor.idleEventLocked(idle.LifecycleInput{Event: idle.EventRuntimeReady, RuntimeEpoch: snapshot.RuntimeEpoch,
		Host: tracker.Snapshot(), ConfigRevision: actor.idleState.ConfigRevision, TransitionID: actor.idleState.TransitionID})
	return nil
}
