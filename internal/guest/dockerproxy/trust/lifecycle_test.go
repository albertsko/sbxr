package trust

import (
	"context"
	"os"
	"testing"
	"testing/synctest"
)

func TestMountReconcileSerializesContainerLifecycle(t *testing.T) {
	t.Parallel()

	const snapshot = "snapshot"

	for _, first := range []string{snapshot, "pending create", "mounted create"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()

			ca := testCertificate(t, "vm-ca", 1)
			dir := t.TempDir()

			synctest.Test(t, func(t *testing.T) {
				manager := newStateTestManager(dir, ca)

				const (
					token = "11111111111111111111111111111111"
					id    = "new-container"
				)

				path := manager.bundlePath(token)
				release := make(chan struct{})
				sampled := false
				prepared := false
				mounted := false

				create := func() error {
					unlock, err := manager.LockContainerLifecycle(t.Context())
					if err != nil {
						return err
					}
					defer unlock()

					if err := manager.createBundle(token, ca, manager.snapshot); err != nil {
						return err
					}

					manager.pending[token] = bundleRecord{Token: token, Generation: 1}
					prepared = true

					if first == "pending create" {
						<-release
					}

					mounted = true

					if first == "mounted create" {
						<-release
					}

					return manager.Commit(t.Context(), token, id)
				}

				reconcile := func() error {
					return manager.Reconcile(t.Context(), func(context.Context) (map[string][]string, error) {
						inventory := make(map[string][]string)
						if mounted {
							inventory[id] = []string{path}
						}

						sampled = true

						if first == snapshot {
							<-release // This empty list must be applied before the create can prepare its bundle.
						}

						return inventory, nil
					})
				}

				begin, contend := create, reconcile
				if first == snapshot {
					begin, contend = reconcile, create
				}

				result := make(chan error, 2)

				go func() { result <- begin() }()

				synctest.Wait()

				go func() { result <- contend() }()

				synctest.Wait()

				if sampled == prepared {
					t.Errorf("overlapping lifecycle phases: sampled=%t prepared=%t", sampled, prepared)
				}

				close(release)

				for range 2 {
					if err := <-result; err != nil {
						t.Fatal(err)
					}
				}

				if _, err := manager.Report(id); err != nil {
					t.Fatal(err)
				}

				if _, err := os.Stat(path); err != nil {
					t.Fatalf("live trust mount removed: %v", err)
				}

				if err := manager.Commit(t.Context(), token, id); err == nil {
					t.Fatal("missing token incorrectly accepted after commit")
				}
			})
		})
	}
}
