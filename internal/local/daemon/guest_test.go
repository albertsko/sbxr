package daemon

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/albertsko/sbxr/internal/guestdist"
	"github.com/albertsko/sbxr/internal/host/layout"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func TestGuestFirstUseAndUpgrade(t *testing.T) {
	t.Parallel()
	first, second := newDataInitHost(t), newDataInitHost(t)
	first.ctx, second.ctx = t.Context(), t.Context()
	second.daemon = first.daemon
	first.daemon.image = layout.Paths{
		LibDir: "/host/lib", Libkrun: "/host/lib/libkrun", Initramfs: "/host/initramfs.cpio",
		Kernel: "", RootImage: "", Manifest: "",
	}
	selected := guestdist.Payload{Kernel: "/cache/old-kernel", Root: "/cache/old-root"}
	first.daemon.guest = func(context.Context) (guestdist.Payload, error) { return selected, nil }
	first.vm.DesiredRunning, second.vm.DesiredRunning = true, true
	first.mu.Lock()
	old, err := first.launchImageLocked(t.Context())
	first.mu.Unlock()

	if err != nil {
		t.Fatal(err)
	}

	selected = guestdist.Payload{Kernel: "/cache/new-kernel", Root: "/cache/new-root"}

	for _, actor := range []*host{first, second} {
		actor.mu.Lock()
		image, err := actor.launchImageLocked(t.Context())
		actor.mu.Unlock()

		if err != nil {
			t.Fatal(err)
		}

		cfg, err := actor.vmmConfig(image)
		if err != nil {
			t.Fatal(err)
		}

		if cfg.Kernel != selected.Kernel || cfg.Initramfs != "/host/initramfs.cpio" ||
			cfg.LibDir != "/host/lib" || cfg.Disks[0].Path != selected.Root || !cfg.Disks[0].ReadOnly ||
			cfg.Disks[1].Path != actor.paths.DataDisk {
			t.Fatalf("mixed launch config: %+v", cfg)
		}
	}

	if old.Kernel != "/cache/old-kernel" || first.daemon.image.Kernel != "" {
		t.Fatal("upgrade modified an earlier launch or shared image")
	}
}

func TestGuestResolutionRechecksIntentOutsideLock(t *testing.T) {
	t.Parallel()
	actor := newDataInitHost(t)
	actor.ctx = t.Context()
	actor.vm.DesiredRunning = true
	actor.daemon.guest = func(context.Context) (guestdist.Payload, error) {
		actor.mu.Lock()
		defer actor.mu.Unlock()

		actor.vm.DesiredRunning = false

		return guestdist.Payload{Kernel: "/cache/kernel", Root: "/cache/root"}, nil
	}
	actor.mu.Lock()
	_, err := actor.launchImageLocked(t.Context())
	actor.mu.Unlock()

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("superseded launch = %v", err)
	}
}

func TestGuestResolutionOnEveryLaunchPath(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"wake", "adopt", "recover"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			actor := newDataInitHost(t)
			actor.ctx = t.Context()
			actor.logger = slog.New(slog.NewTextHandler(t.Output(), nil))
			actor.lifecycle = api.HostStateStopped
			actor.vm.Intent = ""
			actor.daemon.restartBackoff = 1
			called := false
			missing := errors.New("offline guest cache is missing")
			actor.daemon.guest = func(context.Context) (guestdist.Payload, error) {
				actor.mu.Lock()
				defer actor.mu.Unlock()

				called = true

				return guestdist.Payload{}, missing
			}

			switch path {
			case "wake":
				actor.mu.Lock()
				err := actor.spawnForWakeLocked(t.Context(), 1)
				actor.mu.Unlock()

				if !errors.Is(err, missing) {
					t.Fatalf("wake resolution error: %v", err)
				}
			case "adopt":
				if err := actor.adopt(t.Context()); !errors.Is(err, missing) {
					t.Fatalf("adoption resolution error: %v", err)
				}
			case "recover":
				actor.network = nil
				actor.checkProcesses()
			}

			if !called || len(actor.vm.Processes) != 0 || actor.lifecycle != api.HostStateFailed {
				t.Fatalf("%s bypassed offline verification: called=%v state=%+v", path, called, actor.vm)
			}
		})
	}
}

func TestRecoveryBackoffDoesNotSupersedeGuestResolution(t *testing.T) {
	t.Parallel()
	actor := newDataInitHost(t)
	actor.logger = slog.New(slog.NewTextHandler(t.Output(), nil))
	actor.lifecycle = api.HostStateFailed
	actor.network = nil
	actor.daemon.restartBackoff = time.Second
	generation := actor.vm.Generation

	synctest.Test(t, func(t *testing.T) {
		actor.ctx = t.Context()
		go actor.checkProcesses()

		synctest.Wait()
		actor.mu.Lock()
		actor.resolvingGuest = true
		actor.mu.Unlock()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		actor.mu.Lock()
		defer actor.mu.Unlock()

		if actor.vm.Generation != generation {
			t.Fatalf(
				"recovery superseded in-flight guest resolution: generation %d -> %d",
				generation,
				actor.vm.Generation,
			)
		}
	})
}
