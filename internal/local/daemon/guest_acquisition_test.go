package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/albertsko/sbxr/internal/guestdist"
	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func TestGuestAcquisitionInterruptionIsNotAmbiguousSpawn(t *testing.T) {
	t.Parallel()

	actor := newDataInitHost(t)
	actor.ctx = t.Context()
	actor.logger = slog.New(slog.NewTextHandler(t.Output(), nil))
	actor.lifecycle = api.HostStateStopped
	actor.network = nil
	actor.vm.DesiredRunning = false

	actor.vm.Intent = ""
	if err := actor.daemon.vms.Write(t.Context(), actor.name, actor.vm); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	entered, done := make(chan struct{}), make(chan error, 1)

	actor.daemon.guest = func(ctx context.Context) (guestdist.Payload, error) {
		close(entered)
		<-ctx.Done()

		return guestdist.Payload{}, ctx.Err()
	}
	go func() {
		actor.mu.Lock()
		err := actor.spawnForWakeLocked(ctx, 1)
		actor.mu.Unlock()

		done <- err
	}()

	<-entered

	saved, err := actor.daemon.vms.Load(t.Context(), actor.name)
	if err != nil {
		t.Fatal(err)
	}

	cancel()
	<-done

	if saved.Intent == state.IntentWake {
		t.Fatal("guest acquisition persisted an ambiguous spawn")
	}

	fresh := newDataInitHost(t)
	fresh.ctx = t.Context()
	fresh.logger = actor.logger
	fresh.network = nil
	fresh.lifecycle = api.HostStateStopped
	fresh.vm = saved
	fresh.name = actor.name

	fresh.daemon.vms = actor.daemon.vms
	if err := fresh.adopt(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := fresh.stop(t.Context()); err != nil {
		t.Fatalf("stop after interrupted acquisition: %v", err)
	}

	acquired := errors.New("acquisition reached")
	fresh.daemon.guest = func(context.Context) (guestdist.Payload, error) {
		return guestdist.Payload{}, acquired
	}
	fresh.mu.Lock()
	err = fresh.spawnForWakeLocked(t.Context(), 2)
	fresh.mu.Unlock()

	if !errors.Is(err, acquired) {
		t.Fatalf("start after interrupted acquisition: %v", err)
	}
}

func TestGuestAcquisitionKeepsRealAmbiguousSpawnClosed(t *testing.T) {
	t.Parallel()

	actor := newDataInitHost(t)
	actor.ctx = t.Context()
	actor.network = nil
	actor.vm.Intent = state.IntentWake

	actor.vm.TransitionID = 1
	if err := actor.daemon.vms.Write(t.Context(), actor.name, actor.vm); err != nil {
		t.Fatal(err)
	}

	saved, err := actor.daemon.vms.Load(t.Context(), actor.name)
	if err != nil {
		t.Fatal(err)
	}

	actor.vm = saved
	if err := actor.adopt(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := actor.stop(t.Context()); err == nil || !strings.Contains(err.Error(), "process reconciliation") {
		t.Fatalf("ambiguous spawn stop returned %v", err)
	}

	actor.mu.Lock()
	err = actor.spawnForWakeLocked(t.Context(), 2)
	actor.mu.Unlock()

	if err == nil || !strings.Contains(err.Error(), "process reconciliation") {
		t.Fatalf("ambiguous spawn start returned %v", err)
	}
}

func TestGuestAcquisitionHasNoBootDeadline(t *testing.T) {
	t.Parallel()
	actor := newDataInitHost(t)
	actor.lifecycle = api.HostStateStopped
	actor.network = nil
	actor.logger = slog.New(slog.NewTextHandler(t.Output(), nil))
	synctest.Test(t, func(t *testing.T) {
		actor.ctx = t.Context()
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})

		actor.daemon.guest = func(ctx context.Context) (guestdist.Payload, error) {
			close(entered)

			select {
			case <-ctx.Done():
				return guestdist.Payload{}, ctx.Err()
			case <-release:
				if err := ctx.Err(); err != nil {
					t.Errorf("acquisition consumed boot deadline: %v", err)
				}

				return guestdist.Payload{Kernel: "/guest/kernel", Root: "/guest/root"}, nil
			}
		}
		go func() {
			actor.runWake(1, time.Now(), actor.adminEpoch.Load(), audit.Manual)
			close(done)
		}()

		<-entered
		time.Sleep(bootToReadyTimeout + time.Second)
		synctest.Wait()

		select {
		case <-done:
			t.Error("wake timed out while acquiring the guest")
		default:
		}

		close(release)
		<-done
	})
}

func TestGuestAcquisitionFailedManualWakeDoesNotRetry(t *testing.T) {
	t.Parallel()

	actor := newDataInitHost(t)
	actor.ctx = t.Context()
	actor.logger = slog.New(slog.NewTextHandler(t.Output(), nil))
	actor.lifecycle = api.HostStateStopped
	actor.network = nil
	actor.vm.DesiredRunning = false
	actor.vm.Intent = ""
	actor.daemon.restartBackoff = time.Nanosecond
	acquisitions := 0
	actor.daemon.guest = func(context.Context) (guestdist.Payload, error) {
		acquisitions++
		return guestdist.Payload{}, errors.New("offline guest unavailable")
	}

	actor.runWake(1, time.Now(), actor.adminEpoch.Load(), audit.Manual)
	actor.checkProcesses()

	if acquisitions != 1 || actor.vm.DesiredRunning || actor.vm.Intent != "" {
		t.Fatalf("failed manual wake retried: acquisitions=%d desired=%v intent=%q",
			acquisitions, actor.vm.DesiredRunning, actor.vm.Intent)
	}
}

func TestGuestAcquisitionCanceledByStopOrShutdown(t *testing.T) {
	t.Parallel()

	for _, action := range []string{"stop", "shutdown"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			actor := newDataInitHost(t)
			actor.lifecycle = api.HostStateStopped
			actor.network = nil
			actor.logger = slog.New(slog.NewTextHandler(t.Output(), nil))

			ctx, shutdown := context.WithCancel(t.Context())
			defer shutdown()

			actor.ctx = ctx
			entered, canceled, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)

			actor.daemon.guest = func(ctx context.Context) (guestdist.Payload, error) {
				close(entered)
				<-ctx.Done()
				close(canceled)

				return guestdist.Payload{}, ctx.Err()
			}
			go func() {
				actor.mu.Lock()
				err := actor.startLocked(t.Context())
				actor.mu.Unlock()

				done <- err
			}()

			<-entered

			if action == "stop" {
				if err := actor.stop(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				shutdown()
			}

			select {
			case <-canceled:
			case <-time.After(time.Second):
				shutdown()
				t.Fatal("acquisition did not observe lifecycle cancellation")
			}

			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled launch returned %v", err)
			}

			if len(actor.vm.Processes) != 0 {
				t.Fatal("canceled acquisition launched workers")
			}
		})
	}
}
