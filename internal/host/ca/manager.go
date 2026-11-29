// Package ca manages durable per-host-VM certificate authorities.
package ca

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

const (
	phaseActive             = "active"
	phasePendingPublication = "pending_publication"
	phaseCleanup            = "cleanup"
	phaseDegraded           = "degraded"

	operationProvision = "provision"
	operationMigrate   = "migrate"
	operationRotate    = "rotate"
	operationCleanup   = "cleanup"
	operationRemove    = "remove"

	reasonStoreUnavailable   = "store_unavailable"
	reasonLocked             = "locked"
	reasonApprovalRequired   = "approval_required"
	reasonHelperIntegrity    = "helper_integrity"
	reasonProtocolMismatch   = "protocol_mismatch"
	reasonLaunchFailure      = "launch_failure"
	reasonMissing            = "missing"
	reasonTimeout            = "timeout"
	reasonUnavailable        = "unavailable"
	reasonCleanupPending     = "cleanup_pending"
	reasonPendingPublication = "pending_publication"
	reasonMigrationPending   = "migration_pending"
	reasonKeyMismatch        = "key_mismatch"
)

// KeyStore stores private CA keys by durable host identity and generation.
type KeyStore interface {
	Create(ctx context.Context, hostID string, generation uint64, key []byte) error
	Read(ctx context.Context, hostID string, generation uint64) ([]byte, error)
	Delete(ctx context.Context, hostID string, generation uint64) error
	Check(ctx context.Context, hostID string, generation uint64) error
}

// Options configures a per-host-VM CA manager.
type Options struct {
	HostID    string
	StateDir  string
	PublicDir string
	Stores    map[string]KeyStore
}

// Public is the nonsecret CA identity safe to export.
type Public struct {
	HostID      string
	Store       string
	Fingerprint string
	Generation  uint64
	PEM         []byte
}

// Status reports the public CA and its durable transition state.
type Status struct {
	Public       Public
	DesiredStore string
	Phase        string
	Reason       string
}

// Manager serializes CA lifecycle changes.
type Manager struct {
	mu sync.Mutex

	hostID    string
	stateDir  string
	publicDir string
	stores    map[string]KeyStore
	state     *diskState
	public    Public
	reason    string
	closed    bool
}

// New validates paths and returns a CA manager without creating an identity.
func New(opts Options) (*Manager, error) {
	if err := validateOptions(opts); err != nil {
		return nil, err
	}

	if _, err := ensurePrivateDirectory(opts.StateDir); err != nil {
		return nil, fmt.Errorf("prepare CA state directory: %w", err)
	}

	if err := ensurePublicDirectory(opts.PublicDir); err != nil {
		return nil, err
	}

	return &Manager{
		mu:        sync.Mutex{},
		hostID:    opts.HostID,
		stateDir:  opts.StateDir,
		publicDir: opts.PublicDir,
		stores:    maps.Clone(opts.Stores),
		state:     nil,
		public:    Public{},
		reason:    "",
		closed:    false,
	}, nil
}

// Provision creates the first CA only from positively never-provisioned state.
func (manager *Manager) Provision(
	ctx context.Context,
	storeName string,
) (Public, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if err := manager.ready(ctx); err != nil {
		return Public{}, err
	}

	store, err := manager.store(storeName)
	if err != nil {
		return Public{}, err
	}

	if state, err := readState(manager.stateDir); err == nil {
		manager.setState(state)
		return Public{}, errors.New("CA identity is already provisioned")
	} else if !errors.Is(err, os.ErrNotExist) {
		return Public{}, err
	}

	if journal, err := readJournal(manager.stateDir); err == nil {
		if journal.Operation != operationProvision ||
			journal.TargetStore != storeName {
			return Public{}, errors.New("another CA transition is pending")
		}

		recovered, recoverErr := manager.recoverProvision(ctx, journal)
		if recoverErr == nil && recovered.Generation != 0 {
			return recovered, nil
		}

		if recoverErr != nil {
			return Public{}, recoverErr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Public{}, err
	}

	if err := requireNeverProvisioned(manager.stateDir); err != nil {
		return Public{}, err
	}

	key, public, err := generateRoot(manager.hostID, storeName, 1)
	if err != nil {
		return Public{}, err
	}
	defer clear(key)

	journal := transitionJournal{
		Version:          diskVersion,
		Operation:        operationProvision,
		SourceStore:      "",
		SourceGeneration: 0,
		TargetStore:      storeName,
		TargetGeneration: public.Generation,
		Fingerprint:      public.Fingerprint,
		PEM:              bytes.Clone(public.PEM),
	}
	if err := writeJournal(manager.stateDir, journal); err != nil {
		return Public{}, err
	}

	if err := writeProvisionedMarker(manager.stateDir, manager.hostID); err != nil {
		_ = removeJournal(manager.stateDir)
		return Public{}, err
	}

	if err := store.Create(ctx, manager.hostID, public.Generation, key); err != nil {
		manager.reason = storeFailureReason(err)
		return Public{}, fmt.Errorf("create CA key: %w", err)
	}

	return manager.finalizeProvision(ctx, journal)
}

// Start recovers transitions and applies a desired store migration.
func (manager *Manager) Start(
	ctx context.Context,
	desiredStore string,
) (Public, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if err := manager.ready(ctx); err != nil {
		return Public{}, err
	}

	if _, err := manager.store(desiredStore); err != nil {
		return Public{}, err
	}

	if err := manager.recover(ctx); err != nil {
		return Public{}, err
	}

	if err := manager.load(ctx); err != nil {
		return Public{}, err
	}

	if manager.state.Phase == phasePendingPublication {
		manager.state.DesiredStore = desiredStore
		if err := writeState(manager.stateDir, *manager.state); err != nil {
			return Public{}, err
		}

		return clonePublic(manager.public), nil
	}

	if manager.state.ActiveStore == desiredStore {
		manager.state.DesiredStore = desiredStore
		if manager.state.Phase == phaseDegraded {
			manager.state.Phase = phaseActive
			manager.state.Reason = ""
		}

		if err := writeState(manager.stateDir, *manager.state); err != nil {
			return Public{}, err
		}

		manager.reason = manager.state.Reason

		return clonePublic(manager.public), nil
	}

	return manager.migrate(ctx, desiredStore)
}

// Load adopts an existing identity without migration or generation.
func (manager *Manager) Load(ctx context.Context) (Public, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if err := manager.ready(ctx); err != nil {
		return Public{}, err
	}

	if _, err := readJournal(manager.stateDir); err == nil {
		return Public{}, errors.New("CA transition recovery requires Start")
	} else if !errors.Is(err, os.ErrNotExist) {
		return Public{}, err
	}

	if err := manager.load(ctx); err != nil {
		return Public{}, err
	}

	return clonePublic(manager.public), nil
}

// Rotate stages a new generation pending publication.
func (manager *Manager) Rotate(ctx context.Context) (Public, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if err := manager.ready(ctx); err != nil {
		return Public{}, err
	}

	if err := manager.noTransition(); err != nil {
		return Public{}, err
	}

	if err := manager.load(ctx); err != nil {
		return Public{}, err
	}

	if manager.state.Phase != phaseActive {
		return Public{}, errors.New("CA generation is not active")
	}

	if manager.state.Generation == math.MaxUint64 {
		return Public{}, errors.New("CA generation is exhausted")
	}

	generation := manager.state.Generation + 1

	key, public, err := generateRoot(
		manager.hostID,
		manager.state.ActiveStore,
		generation,
	)
	if err != nil {
		return Public{}, err
	}
	defer clear(key)

	journal := transitionJournal{
		Version:          diskVersion,
		Operation:        operationRotate,
		SourceStore:      manager.state.ActiveStore,
		SourceGeneration: manager.state.Generation,
		TargetStore:      manager.state.ActiveStore,
		TargetGeneration: generation,
		Fingerprint:      public.Fingerprint,
		PEM:              bytes.Clone(public.PEM),
	}
	if err := writeJournal(manager.stateDir, journal); err != nil {
		return Public{}, err
	}

	store := manager.stores[journal.TargetStore]
	if err := store.Create(ctx, manager.hostID, generation, key); err != nil {
		degradeErr := manager.degrade(storeFailureReason(err))

		return Public{}, errors.Join(
			fmt.Errorf("create rotated CA key: %w", err),
			degradeErr,
		)
	}

	return manager.finalizeRotation(ctx, journal)
}

// MarkPublished enables a staged generation after guest publication succeeds.
func (manager *Manager) MarkPublished(
	ctx context.Context,
	generation uint64,
) error {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if err := manager.ready(ctx); err != nil {
		return err
	}

	if err := manager.noTransition(); err != nil {
		return err
	}

	if err := manager.load(ctx); err != nil {
		return err
	}

	if manager.state.Phase != phasePendingPublication ||
		manager.state.Generation != generation {
		return errors.New("CA generation is not pending publication")
	}

	journal := transitionJournal{
		Version:          diskVersion,
		Operation:        operationCleanup,
		SourceStore:      manager.state.PreviousStore,
		SourceGeneration: manager.state.PreviousGeneration,
		TargetStore:      manager.state.ActiveStore,
		TargetGeneration: manager.state.Generation,
		Fingerprint:      manager.state.Fingerprint,
		PEM:              bytes.Clone(manager.public.PEM),
	}
	if err := writeJournal(manager.stateDir, journal); err != nil {
		return err
	}

	manager.state.Phase = phaseCleanup

	manager.state.Reason = reasonCleanupPending
	if err := writeState(manager.stateDir, *manager.state); err != nil {
		return err
	}

	if err := manager.cleanupOld(ctx, journal); err != nil {
		manager.reason = reasonCleanupPending
		return err
	}

	return nil
}

// Leaf issues a short-lived single-DNS-SAN server certificate.
func (manager *Manager) Leaf(
	ctx context.Context,
	domain string,
	generation uint64,
) (tls.Certificate, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if err := manager.ready(ctx); err != nil {
		return tls.Certificate{}, err
	}

	if err := validateDomain(domain); err != nil {
		return tls.Certificate{}, err
	}

	if err := manager.load(ctx); err != nil {
		return tls.Certificate{}, err
	}

	if err := manager.checkLocked(ctx, generation); err != nil {
		return tls.Certificate{}, err
	}

	store := manager.stores[manager.state.ActiveStore]

	key, err := store.Read(ctx, manager.hostID, generation)
	if err != nil {
		degradeErr := manager.degrade(storeFailureReason(err))

		return tls.Certificate{}, errors.Join(
			fmt.Errorf("read CA key for leaf: %w", err),
			degradeErr,
		)
	}
	defer clear(key)

	return issueLeaf(domain, manager.public.PEM, key)
}

// Check validates the active generation and private/public key match.
func (manager *Manager) Check(
	ctx context.Context,
	generation uint64,
) error {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if err := manager.ready(ctx); err != nil {
		return err
	}

	if err := manager.load(ctx); err != nil {
		return err
	}

	return manager.checkLocked(ctx, generation)
}

// Status returns a nonsecret immutable snapshot.
func (manager *Manager) Status() Status {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	status := Status{
		Public:       clonePublic(manager.public),
		DesiredStore: "",
		Phase:        phaseDegraded,
		Reason:       manager.reason,
	}
	if manager.state != nil {
		status.DesiredStore = manager.state.DesiredStore
		status.Phase = manager.state.Phase

		status.Reason = manager.state.Reason
		if manager.reason != "" {
			status.Reason = manager.reason
		}
	}

	return status
}

// Remove deletes every owned generation and public lifecycle file.
func (manager *Manager) Remove(ctx context.Context) error {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	if err := manager.ready(ctx); err != nil {
		return err
	}

	if err := manager.recover(ctx); err != nil {
		return err
	}

	if err := manager.load(ctx); err != nil {
		return err
	}

	journal := transitionJournal{
		Version:          diskVersion,
		Operation:        operationRemove,
		SourceStore:      manager.state.PreviousStore,
		SourceGeneration: manager.state.PreviousGeneration,
		TargetStore:      manager.state.ActiveStore,
		TargetGeneration: manager.state.Generation,
		Fingerprint:      manager.state.Fingerprint,
		PEM:              bytes.Clone(manager.public.PEM),
	}
	if err := writeJournal(manager.stateDir, journal); err != nil {
		return err
	}

	if err := manager.removeKeys(ctx, journal); err != nil {
		manager.state.Phase = phaseDegraded
		manager.state.Reason = reasonCleanupPending
		_ = writeState(manager.stateDir, *manager.state)
		manager.reason = reasonCleanupPending

		return err
	}

	if err := removePublicFiles(manager.publicDir); err != nil {
		return err
	}

	if err := removeLifecycleFiles(manager.stateDir); err != nil {
		return err
	}

	manager.state = nil
	manager.public = Public{}
	manager.reason = ""

	return nil
}

// Close clears manager state and prevents further operations.
func (manager *Manager) Close() error {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	manager.closed = true
	manager.state = nil
	clear(manager.public.PEM)
	manager.public = Public{}
	manager.reason = ""

	return nil
}

func (manager *Manager) migrate(
	ctx context.Context,
	desiredStore string,
) (Public, error) {
	journal := transitionJournal{
		Version:          diskVersion,
		Operation:        operationMigrate,
		SourceStore:      manager.state.ActiveStore,
		SourceGeneration: manager.state.Generation,
		TargetStore:      desiredStore,
		TargetGeneration: manager.state.Generation,
		Fingerprint:      manager.state.Fingerprint,
		PEM:              bytes.Clone(manager.public.PEM),
	}
	manager.state.DesiredStore = desiredStore
	manager.state.Phase = phaseDegraded

	manager.state.Reason = reasonMigrationPending
	if err := writeState(manager.stateDir, *manager.state); err != nil {
		return Public{}, err
	}

	if err := writeJournal(manager.stateDir, journal); err != nil {
		return Public{}, err
	}

	if err := manager.completeMigration(ctx, journal); err != nil {
		manager.reason = storeFailureReason(err)
		return Public{}, err
	}

	return clonePublic(manager.public), nil
}

func (manager *Manager) completeMigration(
	ctx context.Context,
	journal transitionJournal,
) error {
	source := manager.stores[journal.SourceStore]
	target := manager.stores[journal.TargetStore]

	key, err := source.Read(ctx, manager.hostID, journal.SourceGeneration)
	if err != nil {
		return fmt.Errorf("read migration source CA key: %w", err)
	}
	defer clear(key)

	if err := verifyKeyPublic(key, journal.PEM); err != nil {
		return err
	}

	if err := target.Create(
		ctx,
		manager.hostID,
		journal.TargetGeneration,
		key,
	); err != nil {
		targetKey, readErr := target.Read(
			ctx,
			manager.hostID,
			journal.TargetGeneration,
		)
		if readErr != nil {
			return fmt.Errorf("create migration target CA key: %w", err)
		}
		defer clear(targetKey)

		if !equalKey(targetKey, key) {
			return errors.New("migration target contains an unrelated CA key")
		}
	}

	targetKey, err := target.Read(ctx, manager.hostID, journal.TargetGeneration)
	if err != nil {
		return fmt.Errorf("verify migration target CA key: %w", err)
	}
	defer clear(targetKey)

	if err := verifyKeyPublic(targetKey, journal.PEM); err != nil {
		return err
	}

	manager.state.ActiveStore = journal.TargetStore
	manager.state.DesiredStore = journal.TargetStore
	manager.state.Phase = phaseCleanup

	manager.state.Reason = reasonCleanupPending
	if err := writeState(manager.stateDir, *manager.state); err != nil {
		return err
	}

	manager.setState(*manager.state)

	if err := source.Delete(
		ctx,
		manager.hostID,
		journal.SourceGeneration,
	); err != nil && !isMissingKey(err) {
		return fmt.Errorf("remove migration source CA key: %w", err)
	}

	manager.state.Phase = phaseActive

	manager.state.Reason = ""
	if err := writeState(manager.stateDir, *manager.state); err != nil {
		return err
	}

	if err := removeJournal(manager.stateDir); err != nil {
		return err
	}

	manager.setState(*manager.state)

	return nil
}

func (manager *Manager) checkLocked(
	ctx context.Context,
	generation uint64,
) error {
	if manager.state.Generation != generation {
		return errors.New("CA generation is stale")
	}

	if manager.state.Phase != phaseActive && manager.state.Phase != phaseCleanup {
		return errors.New("CA generation is not published")
	}

	store := manager.stores[manager.state.ActiveStore]
	if err := store.Check(ctx, manager.hostID, generation); err != nil {
		degradeErr := manager.degrade(storeFailureReason(err))
		return errors.Join(fmt.Errorf("check CA key: %w", err), degradeErr)
	}

	key, err := store.Read(ctx, manager.hostID, generation)
	if err != nil {
		degradeErr := manager.degrade(storeFailureReason(err))

		return errors.Join(
			fmt.Errorf("read CA key during check: %w", err),
			degradeErr,
		)
	}
	defer clear(key)

	if err := verifyKeyPublic(key, manager.public.PEM); err != nil {
		return errors.Join(err, manager.degrade(reasonKeyMismatch))
	}

	manager.reason = ""

	return nil
}

func (manager *Manager) load(ctx context.Context) error {
	state, err := readState(manager.stateDir)
	if errors.Is(err, os.ErrNotExist) {
		if markerErr := verifyProvisionedMarker(manager.stateDir, manager.hostID); markerErr == nil {
			return errors.New("previously provisioned CA state is missing")
		}

		return err
	}

	if err != nil {
		return err
	}

	if state.HostID != manager.hostID {
		return errors.New("CA state belongs to another host VM")
	}

	store, err := manager.store(state.ActiveStore)
	if err != nil {
		return err
	}

	public, err := readPublic(manager.publicDir, state)
	if err != nil {
		return err
	}

	manager.state = &state
	manager.public = public
	manager.reason = state.Reason

	key, err := store.Read(ctx, manager.hostID, state.Generation)
	if err != nil {
		degradeErr := manager.degrade(storeFailureReason(err))
		return errors.Join(fmt.Errorf("read active CA key: %w", err), degradeErr)
	}
	defer clear(key)

	if err := verifyKeyPublic(key, public.PEM); err != nil {
		return errors.Join(err, manager.degrade(reasonKeyMismatch))
	}

	manager.setState(state)

	return nil
}

func (manager *Manager) setState(state diskState) {
	manager.state = &state
	manager.public = Public{
		HostID:      state.HostID,
		Store:       state.ActiveStore,
		Fingerprint: state.Fingerprint,
		Generation:  state.Generation,
		PEM:         bytes.Clone(state.PEM),
	}
	manager.reason = state.Reason
}

func (manager *Manager) ready(ctx context.Context) error {
	if manager.closed {
		return errors.New("CA manager is closed")
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("CA operation context ended: %w", err)
	}

	return nil
}

func (manager *Manager) noTransition() error {
	if _, err := readJournal(manager.stateDir); err == nil {
		return errors.New("another CA transition is pending")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return nil
}

func (manager *Manager) store(name string) (KeyStore, error) {
	store, ok := manager.stores[name]
	if !ok || store == nil {
		return nil, fmt.Errorf("unknown CA key store %q", name)
	}

	return store, nil
}

func (manager *Manager) degrade(reason string) error {
	manager.reason = reason
	if manager.state == nil {
		return nil
	}

	switch manager.state.Phase {
	case phaseActive, phaseDegraded:
		manager.state.Phase = phaseDegraded

		manager.state.Reason = reason
		if err := writeState(manager.stateDir, *manager.state); err != nil {
			return fmt.Errorf("persist degraded CA state: %w", err)
		}
	case phasePendingPublication, phaseCleanup:
	}

	return nil
}

type storeReasoner interface {
	ReasonCode() string
}

func storeFailureReason(err error) string {
	var reasoner storeReasoner
	if !errors.As(err, &reasoner) {
		return reasonStoreUnavailable
	}

	switch reasoner.ReasonCode() {
	case reasonLocked,
		reasonApprovalRequired,
		reasonHelperIntegrity,
		reasonProtocolMismatch,
		reasonLaunchFailure,
		reasonMissing,
		reasonTimeout,
		reasonUnavailable:
		return reasoner.ReasonCode()
	default:
		return reasonStoreUnavailable
	}
}

func clonePublic(public Public) Public {
	public.PEM = bytes.Clone(public.PEM)

	return public
}

func validateOptions(opts Options) error {
	if err := validateHostID(opts.HostID); err != nil {
		return err
	}

	if !filepath.IsAbs(opts.StateDir) || !filepath.IsAbs(opts.PublicDir) {
		return errors.New("CA state and public directories must be absolute")
	}

	if filepath.Clean(opts.StateDir) == filepath.Clean(opts.PublicDir) {
		return errors.New("CA state and public directories must be separate")
	}

	if len(opts.Stores) == 0 {
		return errors.New("CA key stores are empty")
	}

	names := slices.Sorted(maps.Keys(opts.Stores))
	for _, name := range names {
		if name == "" || opts.Stores[name] == nil {
			return errors.New("CA key store name or implementation is invalid")
		}

		for _, character := range name {
			if character >= 'a' && character <= 'z' ||
				character >= '0' && character <= '9' ||
				character == '_' || character == '-' {
				continue
			}

			return fmt.Errorf("CA key store name %q is invalid", name)
		}
	}

	return nil
}

func validateHostID(hostID string) error {
	if hostID == "" || len(hostID) > 128 {
		return errors.New("durable host VM identity is invalid")
	}

	for _, character := range hostID {
		if character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' ||
			character == '.' || character == '_' || character == '-' {
			continue
		}

		return errors.New("durable host VM identity is invalid")
	}

	return nil
}
