package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const trustRollbackTimeout = 5 * time.Second

type trustDefaultUpdate struct {
	rollback func() error
}

func (update *trustDefaultUpdate) commit() {
	update.rollback = nil
}

func (update *trustDefaultUpdate) discard() error {
	if update.rollback == nil {
		return nil
	}

	return update.rollback()
}

func (actor *host) trustSnapshot(context.Context) (guestapi.TrustSnapshot, error) {
	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.certificateAuthority == nil || actor.effective == nil {
		return guestapi.TrustSnapshot{}, errors.New("public trust snapshot is unavailable")
	}

	status := actor.certificateAuthority.Status()
	if status.Public.Generation == 0 || len(status.Public.PEM) == 0 {
		return guestapi.TrustSnapshot{}, errors.New("public trust snapshot is unavailable")
	}

	return guestapi.TrustSnapshot{
		Generation: status.Public.Generation,
		CAPEM:      bytes.Clone(status.Public.PEM),
		Inject:     actor.effective.CATrustInject.Value,
	}, nil
}

func (actor *host) publishTrust(
	ctx context.Context,
	client *guestclient.Client,
) ([]string, error) {
	actor.trustMu.Lock()
	defer actor.trustMu.Unlock()

	snapshot, err := actor.trustSnapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("read public trust snapshot: %w", err)
	}

	response, err := client.UpdateTrust(ctx, snapshot)
	if err != nil {
		return nil, fmt.Errorf("publish public trust snapshot: %w", err)
	}

	if response.Generation != snapshot.Generation {
		return nil, fmt.Errorf(
			"guest acknowledged trust generation %d, want %d",
			response.Generation,
			snapshot.Generation,
		)
	}

	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.certificateAuthority == nil || actor.effective == nil {
		return nil, errors.New("public trust dependencies changed during publication")
	}

	if actor.effective.CATrustInject.Value != snapshot.Inject {
		return nil, errors.New("public trust policy changed during publication")
	}

	status := actor.certificateAuthority.Status()
	if status.Public.Generation != snapshot.Generation ||
		!bytes.Equal(status.Public.PEM, snapshot.CAPEM) {
		return nil, errors.New("public trust generation changed during publication")
	}

	if status.Phase == caPhasePendingPublication {
		if err := actor.certificateAuthority.MarkPublished(ctx, snapshot.Generation); err != nil {
			after := actor.certificateAuthority.Status()
			if after.Phase != caPhaseCleanup {
				return nil, fmt.Errorf("mark CA generation published: %w", err)
			}
		}
	}

	actor.vm.CAPublishedGeneration = snapshot.Generation
	if err := actor.daemon.vms.Write(ctx, actor.name, actor.vm); err != nil {
		return nil, fmt.Errorf("persist published CA generation: %w", err)
	}

	if actor.interceptor == nil && actor.credentialManager != nil {
		proxy, err := actor.newInterceptor(actor.credentialManager)
		if err != nil {
			return nil, err
		}

		actor.interceptor = proxy
	}

	return response.RestartContainers, nil
}

func (actor *host) applyTrustDefaultLocked(
	ctx context.Context,
	effective config.EffectiveHost,
) (trustDefaultUpdate, error) {
	if actor.effective == nil ||
		actor.effective.CATrustInject.Value == effective.CATrustInject.Value ||
		actor.lifecycle != api.HostStateRunning {
		return trustDefaultUpdate{}, nil
	}

	if actor.certificateAuthority == nil {
		return trustDefaultUpdate{}, errors.New("public trust snapshot is unavailable")
	}

	status := actor.certificateAuthority.Status()
	if status.Public.Generation == 0 ||
		len(status.Public.PEM) == 0 ||
		actor.vm.CAPublishedGeneration != status.Public.Generation {
		return trustDefaultUpdate{}, errors.New("public trust generation is not active in the guest")
	}

	oldSnapshot := guestapi.TrustSnapshot{
		Generation: status.Public.Generation,
		CAPEM:      bytes.Clone(status.Public.PEM),
		Inject:     actor.effective.CATrustInject.Value,
	}
	newSnapshot := guestapi.TrustSnapshot{
		Generation: status.Public.Generation,
		CAPEM:      bytes.Clone(status.Public.PEM),
		Inject:     effective.CATrustInject.Value,
	}

	client := guestclient.New(actor.agentSocket())
	if err := updateGuestTrust(ctx, client, newSnapshot); err != nil {
		rollbackErr := rollbackGuestTrust(ctx, client, oldSnapshot)

		return trustDefaultUpdate{}, errors.Join(
			err,
			wrapConfigRollbackError("restore guest trust default", rollbackErr),
		)
	}

	return trustDefaultUpdate{
		rollback: func() error {
			err := rollbackGuestTrust(ctx, client, oldSnapshot)

			return wrapConfigRollbackError("restore guest trust default", err)
		},
	}, nil
}

func rollbackGuestTrust(
	ctx context.Context,
	client *guestclient.Client,
	snapshot guestapi.TrustSnapshot,
) error {
	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trustRollbackTimeout)
	defer cancel()

	return updateGuestTrust(rollbackCtx, client, snapshot)
}

func updateGuestTrust(
	ctx context.Context,
	client *guestclient.Client,
	snapshot guestapi.TrustSnapshot,
) error {
	response, err := client.UpdateTrust(ctx, snapshot)
	if err != nil {
		return fmt.Errorf("publish public trust snapshot: %w", err)
	}

	if response.Generation != snapshot.Generation {
		return fmt.Errorf(
			"guest acknowledged trust generation %d, want %d",
			response.Generation,
			snapshot.Generation,
		)
	}

	return nil
}
