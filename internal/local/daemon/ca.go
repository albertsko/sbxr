package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const (
	hostIDBytes                = 16
	caPhaseActive              = "active"
	caPhaseCleanup             = "cleanup"
	caPhasePendingPublication  = "pending_publication"
	caReasonPendingPublication = "pending_publication"
)

func newHostID() (string, error) {
	value := make([]byte, hostIDBytes)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate durable host VM identity: %w", err)
	}

	return hex.EncodeToString(value), nil
}

func provisionCA(
	ctx context.Context,
	paths state.Paths,
	hostID string,
	store config.CAKeyStore,
) error {
	manager, err := newCAManager(paths, hostID)
	if err != nil {
		return err
	}
	defer func() { _ = manager.Close() }()

	if _, err := manager.Provision(ctx, string(store)); err != nil {
		return fmt.Errorf("provision host VM CA: %w", err)
	}

	return nil
}

func cleanupProvisionedCA(ctx context.Context, paths state.Paths, hostID string) error {
	manager, err := newCAManager(paths, hostID)
	if err != nil {
		return err
	}
	defer func() { _ = manager.Close() }()

	if err := manager.Remove(ctx); err != nil {
		return fmt.Errorf("remove provisioned host VM CA: %w", err)
	}

	return nil
}

func (actor *host) loadCA(
	ctx context.Context,
	allowProvision bool,
	allowDegraded bool,
) error {
	manager, err := newCAManager(actor.paths, actor.vm.HostID)
	if err != nil {
		return err
	}

	if _, err := manager.Load(ctx); err != nil {
		if !allowProvision {
			if allowDegraded {
				actor.certificateAuthority = manager
				actor.caLoadReason = "state_unavailable"

				return nil
			}

			_ = manager.Close()

			return fmt.Errorf("load host VM CA: %w", err)
		}

		store := config.CAKeyStore(actor.vm.CAProvisionStore)
		if store == "" {
			store = config.CAKeyStoreFile
		}

		if store != config.CAKeyStoreFile && store != config.CAKeyStoreKeychain {
			_ = manager.Close()

			return fmt.Errorf("provision host VM CA: unsupported pending store %q", store)
		}

		if _, provisionErr := manager.Provision(ctx, string(store)); provisionErr != nil {
			if allowDegraded {
				actor.certificateAuthority = manager
				actor.caLoadReason = "provision_failed"

				return nil
			}

			_ = manager.Close()

			return errors.Join(
				fmt.Errorf("load host VM CA from credential store that predates encrypted CA keys: %w", err),
				fmt.Errorf(
					"provision host VM CA for credential store that predates encrypted CA keys: %w",
					provisionErr,
				),
			)
		}
	}

	actor.certificateAuthority = manager
	actor.caLoadReason = ""

	return nil
}

func (actor *host) initializeCreatedState(ctx context.Context, vm state.VM) error {
	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.certificateAuthority != nil {
		if err := actor.certificateAuthority.Close(); err != nil {
			return fmt.Errorf("close previous host VM CA: %w", err)
		}

		actor.certificateAuthority = nil
	}

	actor.vm = vm

	return actor.loadCA(ctx, false, false)
}

func (actor *host) startCA(ctx context.Context) error {
	if actor.certificateAuthority == nil {
		return errors.New("host VM CA is unavailable")
	}

	if _, err := actor.certificateAuthority.Start(
		ctx,
		string(actor.effective.CAKeyStore.Value),
	); err != nil {
		return fmt.Errorf("start host VM CA: %w", err)
	}

	actor.caLoadReason = ""

	return nil
}

func (actor *host) removeCA(ctx context.Context) error {
	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.certificateAuthority == nil {
		return nil
	}

	if err := actor.certificateAuthority.Remove(ctx); err != nil {
		return fmt.Errorf("remove host VM CA: %w", err)
	}

	closeErr := actor.certificateAuthority.Close()
	actor.certificateAuthority = nil
	actor.caLoadReason = ""

	if closeErr != nil {
		return fmt.Errorf("close removed host VM CA: %w", closeErr)
	}

	return nil
}

func (actor *host) caStatusLocked() api.CAStatus {
	if actor.certificateAuthority == nil {
		return api.CAStatus{
			ActiveStore:         "",
			DesiredStore:        actor.desiredCAStoreLocked(),
			Generation:          0,
			PublishedGeneration: actor.vm.CAPublishedGeneration,
			Fingerprint:         "",
			Phase:               "degraded",
			Reason:              "not_provisioned",
			Fix:                 "remove and recreate the incomplete host VM",
		}
	}

	status := actor.certificateAuthority.Status()
	if status.Reason == "" && actor.caLoadReason != "" {
		status.Phase = "degraded"
		status.Reason = actor.caLoadReason
	}

	desiredStore := status.DesiredStore
	if desiredStore == "" {
		desiredStore = actor.desiredCAStoreLocked()
	}

	if status.Public.Generation != actor.vm.CAPublishedGeneration &&
		status.Phase == caPhaseActive {
		status.Phase = caPhasePendingPublication
		status.Reason = caReasonPendingPublication
	}

	return api.CAStatus{
		ActiveStore:         status.Public.Store,
		DesiredStore:        desiredStore,
		Generation:          status.Public.Generation,
		PublishedGeneration: actor.vm.CAPublishedGeneration,
		Fingerprint:         status.Public.Fingerprint,
		Phase:               status.Phase,
		Reason:              status.Reason,
		Fix:                 caFix(status.Reason),
	}
}

func (actor *host) desiredCAStoreLocked() string {
	if actor.effective == nil {
		return ""
	}

	return string(actor.effective.CAKeyStore.Value)
}

func caFix(reason string) string {
	switch reason {
	case "":
		return ""
	case caReasonPendingPublication:
		return "start the host VM and wait for container trust publication"
	case "cleanup_pending":
		return "restore access to the previous CA key store and start the host VM"
	case "migration_pending":
		return "restore access to both CA key stores and start the host VM"
	case "store_unavailable":
		return "unlock or restore the configured CA key store, then start the host VM"
	case "locked":
		return "The selected keychain is locked. Unlock it outside sbxr, then retry."
	case "approval_required":
		return "The keychain did not authorize the installed sbxr helper. " +
			"Check the item's access policy outside sbxr, or choose a file source. sbxr will not request approval."
	case "helper_integrity":
		return "The installed keychain helper is missing or differs from the expected artifact. " +
			"Reinstall a verified supported package."
	case "protocol_mismatch":
		return "The installed keychain helper uses an unsupported protocol. Reinstall a verified supported package."
	case "launch_failure":
		return "The installed keychain helper could not be launched. " +
			"Check platform policy and reinstall a verified supported package."
	case "missing":
		return "Restore the existing CA or explicitly rotate it."
	case "timeout":
		return "The keychain operation timed out without requesting approval."
	case credentialReasonUnavailable:
		return "The selected keychain is unavailable."
	case "key_mismatch":
		return "restore the matching CA key or run ca rotate explicitly"
	case "state_unavailable":
		return "restore the durable CA lifecycle files; sbxr will not replace a provisioned identity"
	case "provision_failed":
		return "fix the private CA store and restart the daemon to complete legacy provisioning"
	default:
		return "inspect the daemon log and restore the configured CA key store"
	}
}
