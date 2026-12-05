package ca

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
)

//nolint:gocognit // Recovery keeps every durable operation explicit.
func (manager *Manager) recover(
	ctx context.Context,
) error {
	journal, err := readJournal(manager.stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	switch journal.Operation {
	case operationProvision:
		_, err := manager.recoverProvision(ctx, journal)
		return err
	case operationMigrate:
		state, err := readState(manager.stateDir)
		if err != nil {
			return err
		}

		manager.setState(state)

		if state.ActiveStore == journal.TargetStore {
			if err := manager.stores[journal.SourceStore].Delete(
				ctx,
				manager.hostID,
				journal.SourceGeneration,
			); err != nil && !isMissingKey(err) {
				return fmt.Errorf("finish migration cleanup: %w", err)
			}

			state.Phase = phaseActive

			state.Reason = ""
			if err := writeState(manager.stateDir, state); err != nil {
				return err
			}

			if err := removeJournal(manager.stateDir); err != nil {
				return err
			}

			manager.setState(state)

			return nil
		}

		return manager.completeMigration(ctx, journal)
	case operationRotate:
		store := manager.stores[journal.TargetStore]

		key, readErr := store.Read(
			ctx,
			manager.hostID,
			journal.TargetGeneration,
		)
		if readErr != nil {
			if !isMissingKey(readErr) {
				return fmt.Errorf("recover rotated CA key: %w", readErr)
			}

			if err := removeJournal(manager.stateDir); err != nil {
				return err
			}

			return nil
		}
		defer clear(key)

		if err := verifyKeyPublic(key, journal.PEM); err != nil {
			return err
		}

		_, err := manager.finalizeRotation(ctx, journal)

		return err
	case operationCleanup:
		return manager.cleanupOld(ctx, journal)
	case operationRemove:
		if err := manager.removeKeys(ctx, journal); err != nil {
			return err
		}

		if err := removePublicFiles(manager.publicDir); err != nil {
			return err
		}

		return removeLifecycleFiles(manager.stateDir)
	default:
		return errors.New("unknown CA transition journal operation")
	}
}

func (manager *Manager) recoverProvision(
	ctx context.Context,
	journal transitionJournal,
) (Public, error) {
	store := manager.stores[journal.TargetStore]

	key, err := store.Read(ctx, manager.hostID, journal.TargetGeneration)
	if err != nil {
		if !isMissingKey(err) {
			return Public{}, fmt.Errorf("recover provisioned CA key: %w", err)
		}

		if removeErr := removeJournal(manager.stateDir); removeErr != nil {
			return Public{}, removeErr
		}

		if removeErr := removeProvisionedMarker(manager.stateDir); removeErr != nil {
			return Public{}, removeErr
		}

		return Public{}, nil
	}
	defer clear(key)

	if err := verifyKeyPublic(key, journal.PEM); err != nil {
		return Public{}, err
	}

	return manager.finalizeProvision(ctx, journal)
}

func (manager *Manager) finalizeProvision(
	ctx context.Context,
	journal transitionJournal,
) (Public, error) {
	store := manager.stores[journal.TargetStore]

	key, err := store.Read(ctx, manager.hostID, journal.TargetGeneration)
	if err != nil {
		return Public{}, fmt.Errorf("verify provisioned CA key: %w", err)
	}
	defer clear(key)

	if err := verifyKeyPublic(key, journal.PEM); err != nil {
		return Public{}, err
	}

	state := diskState{
		Version:            diskVersion,
		HostID:             manager.hostID,
		ActiveStore:        journal.TargetStore,
		DesiredStore:       journal.TargetStore,
		Generation:         journal.TargetGeneration,
		Fingerprint:        journal.Fingerprint,
		PEM:                bytes.Clone(journal.PEM),
		Phase:              phaseActive,
		Reason:             "",
		PreviousStore:      "",
		PreviousGeneration: 0,
	}
	if err := writePublic(manager.publicDir, state); err != nil {
		return Public{}, err
	}

	if err := writeState(manager.stateDir, state); err != nil {
		return Public{}, err
	}

	if err := removeJournal(manager.stateDir); err != nil {
		return Public{}, err
	}

	manager.setState(state)

	return clonePublic(manager.public), nil
}

func (manager *Manager) finalizeRotation(
	ctx context.Context,
	journal transitionJournal,
) (Public, error) {
	store := manager.stores[journal.TargetStore]

	key, err := store.Read(ctx, manager.hostID, journal.TargetGeneration)
	if err != nil {
		return Public{}, fmt.Errorf("verify rotated CA key: %w", err)
	}
	defer clear(key)

	if err := verifyKeyPublic(key, journal.PEM); err != nil {
		return Public{}, err
	}

	state, err := readState(manager.stateDir)
	if err != nil {
		return Public{}, err
	}

	state.ActiveStore = journal.TargetStore
	state.DesiredStore = journal.TargetStore
	state.Generation = journal.TargetGeneration
	state.Fingerprint = journal.Fingerprint
	state.PEM = bytes.Clone(journal.PEM)
	state.Phase = phasePendingPublication
	state.Reason = reasonPendingPublication
	state.PreviousStore = journal.SourceStore
	state.PreviousGeneration = journal.SourceGeneration

	if err := writePublic(manager.publicDir, state); err != nil {
		return Public{}, err
	}

	if err := writeState(manager.stateDir, state); err != nil {
		return Public{}, err
	}

	if err := removeJournal(manager.stateDir); err != nil {
		return Public{}, err
	}

	manager.setState(state)

	return clonePublic(manager.public), nil
}

func (manager *Manager) cleanupOld(
	ctx context.Context,
	journal transitionJournal,
) error {
	if journal.SourceStore != "" && journal.SourceGeneration != 0 {
		store := manager.stores[journal.SourceStore]
		if err := store.Delete(
			ctx,
			manager.hostID,
			journal.SourceGeneration,
		); err != nil && !isMissingKey(err) {
			return fmt.Errorf("remove old CA generation: %w", err)
		}
	}

	state, err := readState(manager.stateDir)
	if err != nil {
		return err
	}

	state.Phase = phaseActive
	state.Reason = ""
	state.PreviousStore = ""

	state.PreviousGeneration = 0
	if err := writeState(manager.stateDir, state); err != nil {
		return err
	}

	if err := removeJournal(manager.stateDir); err != nil {
		return err
	}

	manager.setState(state)

	return nil
}

func (manager *Manager) removeKeys(
	ctx context.Context,
	journal transitionJournal,
) error {
	if journal.SourceStore != "" && journal.SourceGeneration != 0 {
		if err := manager.stores[journal.SourceStore].Delete(
			ctx,
			manager.hostID,
			journal.SourceGeneration,
		); err != nil && !isMissingKey(err) {
			return fmt.Errorf("delete previous CA generation: %w", err)
		}
	}

	if journal.TargetStore != "" && journal.TargetGeneration != 0 {
		if err := manager.stores[journal.TargetStore].Delete(
			ctx,
			manager.hostID,
			journal.TargetGeneration,
		); err != nil && !isMissingKey(err) {
			return fmt.Errorf("delete active CA generation: %w", err)
		}
	}

	return nil
}

func isMissingKey(err error) bool {
	return errors.Is(err, os.ErrNotExist)
}
