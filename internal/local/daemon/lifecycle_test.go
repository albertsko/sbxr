package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/state"
)

func TestHostCreateConcurrentRecovery(t *testing.T) {
	t.Parallel()

	for attempt := range 8 {
		t.Run(fmt.Sprint(attempt), func(t *testing.T) {
			t.Parallel()

			service := newUnservedTestDaemon(t)
			if err := service.ensureDirectories(); err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() {
				if actor, ok := service.host(testHostName); ok {
					if err := actor.close(); err != nil {
						t.Errorf("close created host: %v", err)
					}
				}
			})

			done := make(chan struct{})
			recovered := make(chan error, 1)

			go func() {
				recovered <- recoverCreatingHost(t, service, done)
			}()

			created, createErr := service.createHost(t.Context(), testHostName)

			close(done)

			recoverErr := <-recovered

			if createErr != nil {
				t.Fatalf("create host during recovery: %v", createErr)
			}

			if recoverErr != nil {
				t.Fatalf("recover creating host: %v", recoverErr)
			}

			persisted, err := service.vms.Load(t.Context(), testHostName)
			if err != nil {
				t.Fatal(err)
			}

			if persisted.HostID == "" || persisted.CAProvisionPending || persisted.CAProvisionStore != "" {
				t.Fatalf("created provision transition = %+v, want complete", persisted)
			}

			actor, err := service.ensureHost(t.Context(), testHostName)
			if err != nil {
				t.Fatal(err)
			}

			if actor.vm.HostID != persisted.HostID {
				t.Fatalf("actor host ID = %q, persisted = %q", actor.vm.HostID, persisted.HostID)
			}

			status := actor.status().CA
			if status.Generation != 1 || status.ActiveStore != testFileKind ||
				status.Fingerprint == "" || status.Fingerprint != created.Host.CA.Fingerprint {
				t.Fatalf("created CA = %+v, recovered CA = %+v", created.Host.CA, status)
			}
		})
	}
}

func recoverCreatingHost(t *testing.T, service *Daemon, done <-chan struct{}) error {
	t.Helper()

	for {
		// Observe real durable state before asking the supervisor to recover it.
		if _, err := service.vms.Load(t.Context(), testHostName); err == nil {
			_, err = service.ensureHost(t.Context(), testHostName)
			return err
		} else if !errors.Is(err, state.ErrNotFound) {
			return err
		}

		select {
		case <-done:
			return nil
		case <-t.Context().Done():
			return fmt.Errorf("wait for creating host state: %w", t.Context().Err())
		default:
			runtime.Gosched()
		}
	}
}

func TestPendingCAProvisionRecovers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		vm          state.VM
		provisioned bool
	}{
		{
			name: "interrupted fresh provision before CA creation",
			vm: state.VM{
				HostID:                "0123456789abcdef0123456789abcdef",
				CAProvisionPending:    true,
				CAProvisionStore:      testFileKind,
				Generation:            1,
				CAPublishedGeneration: 0,
				DesiredRunning:        false,
				GuestBootID:           "",
				Processes:             nil,
			},
			provisioned: false,
		},
		{
			name: "interrupted fresh provision after CA creation",
			vm: state.VM{
				HostID:                "fedcba9876543210fedcba9876543210",
				CAProvisionPending:    true,
				CAProvisionStore:      testFileKind,
				Generation:            1,
				CAPublishedGeneration: 0,
				DesiredRunning:        false,
				GuestBootID:           "",
				Processes:             nil,
			},
			provisioned: true,
		},
		{
			name: "legacy host without durable identity",
			vm: state.VM{
				HostID:                "",
				CAProvisionPending:    false,
				CAProvisionStore:      "",
				Generation:            1,
				CAPublishedGeneration: 0,
				DesiredRunning:        false,
				GuestBootID:           "",
				Processes:             nil,
			},
			provisioned: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			service := newUnservedTestDaemon(t)

			hostPaths, err := service.vms.EnsureHost(t.Context(), testHostName)
			if err != nil {
				t.Fatal(err)
			}

			if err := service.vms.Write(t.Context(), testHostName, test.vm); err != nil {
				t.Fatal(err)
			}

			if test.provisioned {
				if err := provisionCA(
					t.Context(),
					hostPaths,
					test.vm.HostID,
					config.CAKeyStoreFile,
				); err != nil {
					t.Fatal(err)
				}
			}

			actor, err := service.ensureHost(t.Context(), testHostName)
			if err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() {
				if err := actor.close(); err != nil {
					t.Errorf("close recovered host: %v", err)
				}
			})

			recovered, err := service.vms.Load(t.Context(), testHostName)
			if err != nil {
				t.Fatal(err)
			}

			if recovered.HostID == "" {
				t.Fatal("recovered host has no durable identity")
			}

			if test.vm.HostID != "" && recovered.HostID != test.vm.HostID {
				t.Fatalf("recovered host ID = %q, want %q", recovered.HostID, test.vm.HostID)
			}

			if recovered.CAProvisionPending || recovered.CAProvisionStore != "" {
				t.Fatalf("recovered provision transition = %+v, want complete", recovered)
			}

			status := actor.status().CA

			if status.Generation == 0 || status.ActiveStore != testFileKind {
				t.Fatalf("recovered CA status = %+v", status)
			}
		})
	}
}

func newUnservedTestDaemon(t *testing.T) *Daemon {
	t.Helper()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	//nolint:usetesting // Unix socket paths must stay short and private.
	root, err := os.MkdirTemp(
		home,
		".sbxr-lifecycle-test-",
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove lifecycle test directory: %v", err)
		}
	})

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	service, err := New(Options{
		Dirs: paths.Dirs{
			Config:  filepath.Join(root, "config"),
			State:   filepath.Join(root, "state"),
			Cache:   filepath.Join(root, "cache"),
			Runtime: filepath.Join(root, "run"),
		},
		Executable: executable,
		Version:    testDaemonVersion,
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	return service
}
