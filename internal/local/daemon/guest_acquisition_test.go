package daemon

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/albertsko/sbxr/internal/guestdist"
	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/proto/api"
)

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
