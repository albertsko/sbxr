package ca

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

const (
	testStoreFile  = "file"
	testStoreFileA = "file_a"
	testStoreFileB = "file_b"
)

//nolint:paralleltest // Real tmutil exclusions are process-external and must serialize.
func TestManagerLifecycleRealFileStores(t *testing.T) {
	root := t.TempDir()
	storeA := newRealFileStore(t, filepath.Join(root, "store-a"))
	storeB := newRealFileStore(t, filepath.Join(root, "store-b"))
	options := Options{
		HostID:    "durable-host-1",
		StateDir:  filepath.Join(root, "state"),
		PublicDir: filepath.Join(root, "public"),
		Stores: map[string]KeyStore{
			testStoreFileA: storeA,
			testStoreFileB: storeB,
		},
	}

	manager, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	public1, err := manager.Provision(t.Context(), testStoreFileA)
	if err != nil {
		t.Fatal(err)
	}

	if public1.Generation != 1 || public1.Store != testStoreFileA {
		t.Fatalf("Provision() = %#v, want generation 1 in file_a", public1)
	}

	if err := manager.Check(t.Context(), public1.Generation); err != nil {
		t.Fatal(err)
	}

	verifyLeaf(t, manager, public1, "api.example.com")

	restarted, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	loaded, err := restarted.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if loaded.Fingerprint != public1.Fingerprint {
		t.Fatalf("Load() fingerprint = %q, want %q", loaded.Fingerprint, public1.Fingerprint)
	}

	migrated, err := restarted.Start(t.Context(), testStoreFileB)
	if err != nil {
		t.Fatal(err)
	}

	if migrated.Store != testStoreFileB || migrated.Fingerprint != public1.Fingerprint {
		t.Fatalf("Start(file_b) = %#v, want same identity in file_b", migrated)
	}

	if err := storeA.Check(t.Context(), options.HostID, 1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old store Check() error = %v, want not exist", err)
	}

	migratedBack, err := restarted.Start(t.Context(), testStoreFileA)
	if err != nil {
		t.Fatal(err)
	}

	if migratedBack.Store != testStoreFileA ||
		migratedBack.Fingerprint != public1.Fingerprint {
		t.Fatalf("Start(file_a) = %#v, want same identity back in file_a", migratedBack)
	}

	migrated, err = restarted.Start(t.Context(), testStoreFileB)
	if err != nil {
		t.Fatal(err)
	}

	public2, err := restarted.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if public2.Generation != 2 || public2.Fingerprint == public1.Fingerprint {
		t.Fatalf("Rotate() = %#v, want a distinct generation 2", public2)
	}

	if err := restarted.Check(t.Context(), 2); err == nil {
		t.Fatal("Check(2) succeeded before publication")
	}

	if _, err := restarted.Leaf(t.Context(), "api.example.com", 2); err == nil {
		t.Fatal("Leaf(2) succeeded before publication")
	}

	if err := restarted.MarkPublished(t.Context(), 2); err != nil {
		t.Fatal(err)
	}

	if err := restarted.Check(t.Context(), 2); err != nil {
		t.Fatal(err)
	}

	verifyLeaf(t, restarted, public2, "api.example.com")

	if err := storeB.Check(t.Context(), options.HostID, 1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old generation Check() error = %v, want not exist", err)
	}

	if err := restarted.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(options.StateDir, stateFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state after Remove() error = %v, want not exist", err)
	}

	if entries, err := os.ReadDir(options.PublicDir); err != nil {
		t.Fatal(err)
	} else if len(entries) != 0 {
		t.Fatalf("public directory contains %d entries after Remove(), want 0", len(entries))
	}

	if err := restarted.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := restarted.Load(t.Context()); err == nil {
		t.Fatal("Load() succeeded after Close()")
	}
}

//nolint:paralleltest // Real tmutil exclusions are process-external and must serialize.
func TestManagerRotationJournalRecovery(t *testing.T) {
	root := t.TempDir()
	store := newRealFileStore(t, filepath.Join(root, "store"))
	options := Options{
		HostID:    "durable-host-rotation",
		StateDir:  filepath.Join(root, "state"),
		PublicDir: filepath.Join(root, "public"),
		Stores:    map[string]KeyStore{testStoreFile: store},
	}

	manager, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	public1, err := manager.Provision(t.Context(), testStoreFile)
	if err != nil {
		t.Fatal(err)
	}

	key2, public2, err := generateRoot(options.HostID, testStoreFile, 2)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { clear(key2) })

	journal := transitionJournal{
		Version:          diskVersion,
		Operation:        operationRotate,
		SourceStore:      testStoreFile,
		SourceGeneration: 1,
		TargetStore:      testStoreFile,
		TargetGeneration: 2,
		Fingerprint:      public2.Fingerprint,
		PEM:              public2.PEM,
	}
	if err := writeJournal(options.StateDir, journal); err != nil {
		t.Fatal(err)
	}

	if err := store.Create(t.Context(), options.HostID, 2, key2); err != nil {
		t.Fatal(err)
	}

	restarted, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	recovered, err := restarted.Start(t.Context(), testStoreFile)
	if err != nil {
		t.Fatal(err)
	}

	if recovered.Generation != 2 ||
		recovered.Fingerprint != public2.Fingerprint ||
		recovered.Fingerprint == public1.Fingerprint {
		t.Fatalf("recovered rotation = %#v, want pending generation 2", recovered)
	}

	if status := restarted.Status(); status.Phase != phasePendingPublication {
		t.Fatalf("Status().Phase = %q, want %q", status.Phase, phasePendingPublication)
	}
}

//nolint:paralleltest // Real tmutil exclusions are process-external and must serialize.
func TestManagerMigrationJournalRecovery(t *testing.T) {
	root := t.TempDir()
	storeA := newRealFileStore(t, filepath.Join(root, "store-a"))
	storeB := newRealFileStore(t, filepath.Join(root, "store-b"))
	options := Options{
		HostID:    "durable-host-migration",
		StateDir:  filepath.Join(root, "state"),
		PublicDir: filepath.Join(root, "public"),
		Stores: map[string]KeyStore{
			testStoreFileA: storeA,
			testStoreFileB: storeB,
		},
	}

	manager, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	public, err := manager.Provision(t.Context(), testStoreFileA)
	if err != nil {
		t.Fatal(err)
	}

	journal := transitionJournal{
		Version:          diskVersion,
		Operation:        operationMigrate,
		SourceStore:      testStoreFileA,
		SourceGeneration: 1,
		TargetStore:      testStoreFileB,
		TargetGeneration: 1,
		Fingerprint:      public.Fingerprint,
		PEM:              public.PEM,
	}
	if err := writeJournal(options.StateDir, journal); err != nil {
		t.Fatal(err)
	}

	restarted, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	recovered, err := restarted.Start(t.Context(), testStoreFileB)
	if err != nil {
		t.Fatal(err)
	}

	if recovered.Store != testStoreFileB || recovered.Fingerprint != public.Fingerprint {
		t.Fatalf("recovered migration = %#v, want file_b with original identity", recovered)
	}

	if err := storeA.Check(t.Context(), options.HostID, 1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("migration source Check() error = %v, want not exist", err)
	}
}

//nolint:paralleltest // Real tmutil exclusions are process-external and must serialize.
func TestManagerDoesNotRegenerateLostKey(t *testing.T) {
	root := t.TempDir()
	keyStore := newRealFileStore(t, filepath.Join(root, "store"))
	store := keyStore.(*fileStore)
	options := Options{
		HostID:    "durable-host-lost-key",
		StateDir:  filepath.Join(root, "state"),
		PublicDir: filepath.Join(root, "public"),
		Stores:    map[string]KeyStore{testStoreFile: store},
	}

	manager, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	public, err := manager.Provision(t.Context(), testStoreFile)
	if err != nil {
		t.Fatal(err)
	}

	keyPath, err := store.path(options.HostID, public.Generation)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}

	restarted, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := restarted.Load(t.Context()); err == nil {
		t.Fatal("Load() succeeded with a missing previously provisioned key")
	}

	if _, err := restarted.Provision(t.Context(), testStoreFile); err == nil {
		t.Fatal("Provision() regenerated a missing previously provisioned key")
	}

	if _, err := os.Stat(keyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lost key was recreated: %v", err)
	}
}

//nolint:paralleltest // Real tmutil exclusions are process-external and must serialize.
func TestProvisionRecoversPreparedJournalWithoutKey(t *testing.T) {
	root := t.TempDir()
	store := newRealFileStore(t, filepath.Join(root, "store"))
	options := Options{
		HostID:    "durable-host-prepared-provision",
		StateDir:  filepath.Join(root, "state"),
		PublicDir: filepath.Join(root, "public"),
		Stores:    map[string]KeyStore{testStoreFile: store},
	}

	manager, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	key, prepared, err := generateRoot(options.HostID, testStoreFile, 1)
	if err != nil {
		t.Fatal(err)
	}

	clear(key)

	if err := writeJournal(options.StateDir, transitionJournal{
		Version:          diskVersion,
		Operation:        operationProvision,
		SourceStore:      "",
		SourceGeneration: 0,
		TargetStore:      testStoreFile,
		TargetGeneration: 1,
		Fingerprint:      prepared.Fingerprint,
		PEM:              prepared.PEM,
	}); err != nil {
		t.Fatal(err)
	}

	if err := writeProvisionedMarker(options.StateDir, options.HostID); err != nil {
		t.Fatal(err)
	}

	public, err := manager.Provision(t.Context(), testStoreFile)
	if err != nil {
		t.Fatal(err)
	}

	if public.Generation != 1 {
		t.Fatalf("recovered Provision() generation = %d, want 1", public.Generation)
	}

	if public.Fingerprint == prepared.Fingerprint {
		t.Fatal("prepared journal without a stored key reused an incomplete identity")
	}
}

//nolint:paralleltest // Real tmutil exclusions are process-external and must serialize.
func TestManagerRejectsCorruptState(t *testing.T) {
	root := t.TempDir()
	store := newRealFileStore(t, filepath.Join(root, "store"))
	options := Options{
		HostID:    "durable-host-corrupt-state",
		StateDir:  filepath.Join(root, "state"),
		PublicDir: filepath.Join(root, "public"),
		Stores:    map[string]KeyStore{testStoreFile: store},
	}

	manager, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := manager.Provision(t.Context(), testStoreFile); err != nil {
		t.Fatal(err)
	}

	statePath := filepath.Join(options.StateDir, stateFileName)
	if err := os.WriteFile(statePath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	restarted, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := restarted.Load(t.Context()); err == nil {
		t.Fatal("Load() accepted corrupt durable state")
	}
}

//nolint:paralleltest // Real tmutil exclusions are process-external and must serialize.
func TestManagerPreservesPendingWorkAcrossStoreFaults(t *testing.T) {
	root := t.TempDir()
	keyStore := newRealFileStore(t, filepath.Join(root, "store"))
	store := keyStore.(*fileStore)
	options := Options{
		HostID:    "durable-host-store-faults",
		StateDir:  filepath.Join(root, "state"),
		PublicDir: filepath.Join(root, "public"),
		Stores:    map[string]KeyStore{testStoreFile: store},
	}

	manager, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := manager.Provision(t.Context(), testStoreFile); err != nil {
		t.Fatal(err)
	}

	key1Path, err := store.path(options.HostID, 1)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(key1Path, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := manager.Check(t.Context(), 1); err == nil {
		t.Fatal("Check() succeeded with an unsafe active key")
	}

	if status := manager.Status(); status.Phase != phaseDegraded ||
		status.Reason != reasonStoreUnavailable {
		t.Fatalf("Status() after active-key fault = %#v, want degraded/unavailable", status)
	}

	if err := os.Chmod(key1Path, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := manager.Start(t.Context(), testStoreFile); err != nil {
		t.Fatal(err)
	}

	if status := manager.Status(); status.Phase != phaseActive || status.Reason != "" {
		t.Fatalf("Status() after active-key recovery = %#v, want active", status)
	}

	if _, err := manager.Rotate(t.Context()); err != nil {
		t.Fatal(err)
	}

	key2Path, err := store.path(options.HostID, 2)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(key2Path, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := manager.Start(t.Context(), testStoreFile); err == nil {
		t.Fatal("Start() succeeded with an unsafe unpublished key")
	}

	if status := manager.Status(); status.Phase != phasePendingPublication ||
		status.Reason != reasonStoreUnavailable {
		t.Fatalf("Status() after unpublished-key fault = %#v, want pending/unavailable", status)
	}

	if err := os.Chmod(key2Path, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := manager.Start(t.Context(), testStoreFile); err != nil {
		t.Fatal(err)
	}

	if status := manager.Status(); status.Phase != phasePendingPublication {
		t.Fatalf("Status().Phase after unpublished-key recovery = %q, want pending", status.Phase)
	}

	if err := manager.Check(t.Context(), 2); err == nil {
		t.Fatal("Check() enabled a generation before publication")
	}

	if err := os.Chmod(key1Path, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := manager.MarkPublished(t.Context(), 2); err == nil {
		t.Fatal("MarkPublished() completed despite failed old-key cleanup")
	}

	if status := manager.Status(); status.Phase != phaseCleanup ||
		status.Reason != reasonCleanupPending {
		t.Fatalf("Status() after cleanup fault = %#v, want cleanup pending", status)
	}

	if err := manager.Check(t.Context(), 2); err != nil {
		t.Fatalf("Check() rejected the published generation during cleanup: %v", err)
	}

	if err := os.Chmod(key1Path, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := manager.Start(t.Context(), testStoreFile); err != nil {
		t.Fatal(err)
	}

	if status := manager.Status(); status.Phase != phaseActive || status.Reason != "" {
		t.Fatalf("Status() after cleanup recovery = %#v, want active", status)
	}
}

func TestValidateJournalRejectsRotationWithoutSource(t *testing.T) {
	t.Parallel()

	err := validateJournal(transitionJournal{
		Version:          diskVersion,
		Operation:        operationRotate,
		SourceStore:      "",
		SourceGeneration: 0,
		TargetStore:      testStoreFile,
		TargetGeneration: 2,
		Fingerprint:      "fingerprint",
		PEM:              []byte("certificate"),
	})
	if err == nil {
		t.Fatal("validateJournal() accepted a rotation without a source generation")
	}
}

//nolint:paralleltest // Real tmutil exclusions are process-external and must serialize.
func TestFileStoreModesExclusiveNoFollowAndOwner(t *testing.T) {
	root := t.TempDir()
	keyStore := newRealFileStore(t, filepath.Join(root, "store"))
	store := keyStore.(*fileStore)

	key := []byte("private key bytes")
	if err := store.Create(t.Context(), "host-1", 1, key); err != nil {
		t.Fatal(err)
	}

	if err := store.Create(t.Context(), "host-1", 1, key); err == nil {
		t.Fatal("duplicate Create() succeeded")
	}

	path, err := store.path("host-1", 1)
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	stat := info.Sys().(*syscall.Stat_t)
	if info.Mode().Perm() != 0o600 || stat.Uid != effectiveUID() {
		t.Fatalf("key mode/uid = %04o/%d, want 0600/%d", info.Mode().Perm(), stat.Uid, os.Geteuid())
	}

	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("unrelated"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Read(t.Context(), "host-1", 1); err == nil {
		t.Fatal("Read() followed a symlink")
	}
}

//nolint:paralleltest // Real tmutil exclusions are process-external and must serialize.
func TestTwoManagersHaveIsolatedRoots(t *testing.T) {
	firstManager, firstPublic := newProvisionedManager(t, "host-first")

	secondManager, secondPublic := newProvisionedManager(t, "host-second")
	if firstPublic.Fingerprint == secondPublic.Fingerprint {
		t.Fatal("two host VMs share a CA fingerprint")
	}

	leaf, err := firstManager.Leaf(t.Context(), "api.example.com", 1)
	if err != nil {
		t.Fatal(err)
	}

	leafCertificate, err := x509.ParseCertificate(leaf.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}

	secondPool := x509.NewCertPool()
	if !secondPool.AppendCertsFromPEM(secondPublic.PEM) {
		t.Fatal("append second root")
	}

	if _, err := leafCertificate.Verify(x509.VerifyOptions{
		DNSName: "api.example.com",
		Roots:   secondPool,
	}); err == nil {
		t.Fatal("a leaf from the first host verified under the second host root")
	}

	_ = secondManager
}

func FuzzDiskStateParsing(f *testing.F) {
	state := diskState{
		Version:            diskVersion,
		HostID:             "host-fuzz",
		ActiveStore:        testStoreFile,
		DesiredStore:       testStoreFile,
		Generation:         1,
		Fingerprint:        "ABCD",
		PEM:                []byte("pem"),
		Phase:              phaseActive,
		Reason:             "",
		PreviousStore:      "",
		PreviousGeneration: 0,
	}

	seed, err := json.Marshal(state)
	if err != nil {
		f.Fatal(err)
	}

	f.Add(seed)
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"version":1,"unknown":true}`))

	f.Fuzz(func(_ *testing.T, data []byte) {
		var parsed diskState
		if err := decodeJSON(data, &parsed); err != nil {
			return
		}

		_ = validateState(parsed)
	})
}

func newProvisionedManager(t *testing.T, hostID string) (*Manager, Public) {
	t.Helper()

	root := t.TempDir()
	store := newRealFileStore(t, filepath.Join(root, "store"))

	manager, err := New(Options{
		HostID:    hostID,
		StateDir:  filepath.Join(root, "state"),
		PublicDir: filepath.Join(root, "public"),
		Stores:    map[string]KeyStore{testStoreFile: store},
	})
	if err != nil {
		t.Fatal(err)
	}

	public, err := manager.Provision(t.Context(), testStoreFile)
	if err != nil {
		t.Fatal(err)
	}

	return manager, public
}

func newRealFileStore(t *testing.T, path string) KeyStore {
	t.Helper()

	store, err := NewFileStore(path, realBackupExclude)
	if err != nil {
		t.Fatal(err)
	}

	return store
}

func verifyLeaf(t *testing.T, manager *Manager, public Public, domain string) {
	t.Helper()

	leaf, err := manager.Leaf(t.Context(), domain, public.Generation)
	if err != nil {
		t.Fatal(err)
	}

	certificate, err := x509.ParseCertificate(leaf.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}

	if len(certificate.DNSNames) != 1 || certificate.DNSNames[0] != domain {
		t.Fatalf("leaf DNS names = %v, want [%s]", certificate.DNSNames, domain)
	}

	if certificate.IsCA {
		t.Fatal("leaf certificate is a CA")
	}

	rootBlock, _ := pem.Decode(public.PEM)
	if rootBlock == nil {
		t.Fatal("decode root PEM")
	}

	rootCertificate, err := x509.ParseCertificate(rootBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}

	if len(rootCertificate.PermittedDNSDomains) != 0 {
		t.Fatalf("root has DNS name constraints: %v", rootCertificate.PermittedDNSDomains)
	}

	pool := x509.NewCertPool()
	pool.AddCert(rootCertificate)

	if _, err := certificate.Verify(x509.VerifyOptions{
		DNSName: domain,
		Roots:   pool,
	}); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // Real tmutil exclusions are process-external and must serialize.
func TestPublicSnapshotIsImmutable(t *testing.T) {
	manager, public := newProvisionedManager(t, "host-copy")
	original := bytes.Clone(public.PEM)
	clear(public.PEM)

	loaded, err := manager.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(loaded.PEM, original) {
		t.Fatal("mutating returned Public.PEM changed manager state")
	}
}
