package trust

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestBundleLifecycleAndRestart(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	ca := testCertificate(t, "vm-one", 1)
	roots := testCertificate(t, "image-roots", 2)
	manager := newStateTestManager(stateDir, ca)
	manager.snapshot = Snapshot{Generation: 1, CAPEM: ca, Inject: true}
	manager.hasSnapshot = true
	manager.generation = 1
	manager.caHash = certificateHash(ca)

	const token = "0123456789abcdef0123456789abcdef"
	if err := manager.createBundle(token, roots, manager.snapshot); err != nil {
		t.Fatal(err)
	}

	manager.pending[token] = bundleRecord{
		Token:      token,
		Generation: 1,
		Injected:   []string{"SSL_CERT_FILE"},
		Skipped:    map[string]string{"DENO_CERT": skipReasonImage},
	}
	if err := manager.persist(); err != nil {
		t.Fatal(err)
	}

	if err := manager.Commit(t.Context(), token, "container-one"); err != nil {
		t.Fatal(err)
	}

	report, err := manager.Report("container-one")
	if err != nil {
		t.Fatal(err)
	}

	if report.Generation != 1 ||
		!slices.Equal(report.Injected, []string{"SSL_CERT_FILE"}) ||
		report.Skipped["DENO_CERT"] != "set by image" {
		t.Fatalf("report = %#v", report)
	}

	restarted := newStateTestManager(stateDir, ca)
	if err := restarted.load(); err != nil {
		t.Fatal(err)
	}

	report, err = restarted.Report("container-one")
	if err != nil {
		t.Fatal(err)
	}

	if report.Generation != 1 {
		t.Fatalf("restarted report generation = %d, want 1", report.Generation)
	}

	bundlePath := restarted.bundlePath(token)
	if err := restarted.Remove(t.Context(), "container-one"); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(bundlePath); !os.IsNotExist(err) {
		t.Fatalf("bundle stat after remove = %v, want not exist", err)
	}
}

func TestReconcileCommitsAmbiguousCreateAndCleansStaleBundles(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	ca := testCertificate(t, "vm-one", 3)
	roots := testCertificate(t, "image-roots", 4)
	manager := newStateTestManager(stateDir, ca)

	const (
		pendingToken = "11111111111111111111111111111111"
		staleToken   = "22222222222222222222222222222222"
	)
	for _, token := range []string{pendingToken, staleToken} {
		if err := manager.createBundle(token, roots, Snapshot{Generation: 1, CAPEM: ca, Inject: true}); err != nil {
			t.Fatal(err)
		}
	}

	manager.pending[pendingToken] = bundleRecord{Token: pendingToken, Generation: 1}

	manager.containers["stale-container"] = bundleRecord{Token: staleToken, Generation: 1}
	if err := manager.persist(); err != nil {
		t.Fatal(err)
	}

	mounts := map[string][]string{
		"created-container": {manager.bundlePath(pendingToken)},
		"unrelated":         {"/var/lib/docker/volumes/other"},
	}
	if err := manager.Reconcile(
		t.Context(),
		func(context.Context) (map[string][]string, error) { return mounts, nil },
	); err != nil {
		t.Fatal(err)
	}

	if _, err := manager.Report("created-container"); err != nil {
		t.Fatal(err)
	}

	if _, err := manager.Report("stale-container"); err == nil {
		t.Fatal("stale container report remains after reconciliation")
	}

	if _, err := os.Stat(manager.bundlePath(staleToken)); !os.IsNotExist(err) {
		t.Fatalf("stale bundle stat = %v, want not exist", err)
	}
}

func TestRotationKeepsMountPathStable(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	firstCA := testCertificate(t, "vm-one", 5)
	secondCA := testCertificate(t, "vm-two", 6)
	roots := testCertificate(t, "image-roots", 7)
	manager := newStateTestManager(stateDir, firstCA)

	const token = "33333333333333333333333333333333"
	if err := manager.createBundle(token, roots, Snapshot{Generation: 1, CAPEM: firstCA, Inject: true}); err != nil {
		t.Fatal(err)
	}

	manager.containers["container-one"] = bundleRecord{Token: token, Generation: 1}
	manager.generation = 1
	manager.caHash = certificateHash(firstCA)
	manager.snapshot = Snapshot{Generation: 1, CAPEM: firstCA, Inject: true}
	manager.hasSnapshot = true

	mountPath := manager.bundlePath(token)

	firstCurrent, err := os.Readlink(filepath.Join(mountPath, "current"))
	if err != nil {
		t.Fatal(err)
	}

	affected, err := manager.Update(t.Context(), Snapshot{
		Generation: 2,
		CAPEM:      secondCA,
		Inject:     true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(affected, []string{"container-one"}) {
		t.Fatalf("affected containers = %#v", affected)
	}

	if manager.bundlePath(token) != mountPath {
		t.Fatalf("mount path changed from %s to %s", mountPath, manager.bundlePath(token))
	}

	secondCurrent, err := os.Readlink(filepath.Join(mountPath, "current"))
	if err != nil {
		t.Fatal(err)
	}

	if firstCurrent == secondCurrent {
		t.Fatalf("current generation stayed at %q", firstCurrent)
	}

	caPEM, err := os.ReadFile(filepath.Join(mountPath, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}

	if string(caPEM) != string(withTrailingNewline(secondCA)) {
		t.Fatal("stable ca.pem path did not resolve to the rotated CA")
	}

	bundle, err := os.ReadFile(filepath.Join(mountPath, "ca-bundle.pem"))
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(bundle, append(withTrailingNewline(roots), withTrailingNewline(secondCA)...)) {
		t.Fatal("rotated bundle does not contain image roots followed by the new CA")
	}
}

func TestAbortRemovesPreparedBundle(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	ca := testCertificate(t, "vm-one", 8)
	roots := testCertificate(t, "image-roots", 9)
	manager := newStateTestManager(stateDir, ca)

	const token = "44444444444444444444444444444444"
	if err := manager.createBundle(token, roots, Snapshot{Generation: 1, CAPEM: ca, Inject: true}); err != nil {
		t.Fatal(err)
	}

	manager.pending[token] = bundleRecord{Token: token, Generation: 1}
	if err := manager.persist(); err != nil {
		t.Fatal(err)
	}

	if err := manager.Abort(t.Context(), token); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(manager.bundlePath(token)); !os.IsNotExist(err) {
		t.Fatalf("aborted bundle stat = %v, want not exist", err)
	}
}

func TestAutoRemoveAndPruneCleanup(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	ca := testCertificate(t, "vm-one", 10)
	roots := testCertificate(t, "image-roots", 11)
	manager := newStateTestManager(stateDir, ca)

	const (
		autoRemoveToken = "55555555555555555555555555555555"
		prunedToken     = "66666666666666666666666666666666"
	)
	for _, token := range []string{autoRemoveToken, prunedToken} {
		if err := manager.createBundle(token, roots, Snapshot{Generation: 1, CAPEM: ca, Inject: true}); err != nil {
			t.Fatal(err)
		}
	}

	manager.containers["auto-remove"] = bundleRecord{Token: autoRemoveToken, Generation: 1}

	manager.containers["pruned"] = bundleRecord{Token: prunedToken, Generation: 1}
	if err := manager.persist(); err != nil {
		t.Fatal(err)
	}

	if err := manager.Remove(t.Context(), "auto-remove"); err != nil {
		t.Fatal(err)
	}

	if err := manager.Reconcile(
		t.Context(),
		func(context.Context) (map[string][]string, error) { return map[string][]string{}, nil },
	); err != nil {
		t.Fatal(err)
	}

	for _, token := range []string{autoRemoveToken, prunedToken} {
		if _, err := os.Stat(manager.bundlePath(token)); !os.IsNotExist(err) {
			t.Fatalf("bundle %s stat after cleanup = %v, want not exist", token, err)
		}
	}
}

func newStateTestManager(stateDir string, ca []byte) *Manager {
	return &Manager{
		lifecycle:   make(chan struct{}, 1),
		stateDir:    stateDir,
		mozillaPEM:  ca,
		generation:  1,
		caHash:      certificateHash(ca),
		snapshot:    Snapshot{Generation: 1, CAPEM: ca, Inject: true},
		hasSnapshot: true,
		pending:     make(map[string]bundleRecord),
		containers:  make(map[string]bundleRecord),
	}
}

func testCertificate(t *testing.T, commonName string, serial int64) []byte {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Unix(1, 0),
		NotAfter:              time.Unix(1, 0).Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
