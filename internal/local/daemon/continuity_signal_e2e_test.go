//go:build sbxr_e2e

package daemon

import (
	"context"
	"net/netip"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/idle"
)

func TestContinuityResumeSignal(t *testing.T) { //nolint:paralleltest // SIGUSR2 registration is process-wide.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	d := newEffectiveDNS()
	d.SetOverride([]netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:5301")}, true)
	d.setRunning(new(host), true)

	events := make(chan nativePowerEvent)
	applied := make(chan idle.ContinuityKind, 2)

	done := make(chan struct{})
	go func() {
		defer close(done)

		d.processPower(ctx, nil, events, func(_ context.Context, _ *host, kind idle.ContinuityKind) {
			applied <- kind
		})
	}()

	defer func() {
		cancel()
		<-done
	}()

	// Dispatch through the same loop first, so SIGUSR2 cannot arrive before registration.
	select {
	case events <- nativeSuspend:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	process, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}

	if err := process.Signal(syscall.SIGUSR2); err != nil {
		t.Fatal(err)
	}

	for _, want := range []idle.ContinuityKind{idle.ContinuitySuspend, idle.ContinuityResume} {
		select {
		case got := <-applied:
			if got != want {
				t.Fatalf("continuity event = %v, want %v", got, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	if _, _, available := d.tracker.Snapshot(); !available {
		t.Fatal("resume signal did not refresh running DNS")
	}
}
