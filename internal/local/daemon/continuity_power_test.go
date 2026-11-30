package daemon

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/albertsko/sbxr/internal/host/network/resolver"
	"github.com/albertsko/sbxr/internal/local/idle"
)

func TestContinuityMonitorShutdown(t *testing.T) {
	t.Parallel()

	d := newEffectiveDNS()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d.runContinuity(ctx, nil, nil)
}

func TestContinuityRefreshOnlyRunning(t *testing.T) {
	t.Parallel()

	d := newEffectiveDNS()
	d.SetOverride([]netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:5301")}, true)

	actor := &host{}
	d.setRunning(actor, true)

	if err := d.refreshRunning(t.Context()); err != nil {
		t.Fatal(err)
	}

	if _, _, available := d.tracker.Snapshot(); !available {
		t.Fatal("did not refresh running guest")
	}

	d.setRunning(actor, false)
	d.SetOverride(nil, false)

	if err := d.refreshRunning(t.Context()); err != nil {
		t.Fatal(err)
	}

	if _, _, available := d.tracker.Snapshot(); available {
		t.Fatal("refreshed DNS after last guest stopped")
	}
}

func TestContinuitySuspendWithoutRunningGuests(t *testing.T) {
	t.Parallel()

	d := newEffectiveDNS()
	d.SetOverride([]netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:5301")}, true)

	before, err := d.selectUpstreams(t.Context(), "example.test")
	if err != nil {
		t.Fatal(err)
	}

	// With no active VM the handler must not invoke a host callback or start a guest.
	d.handleContinuity(t.Context(), nil, idle.ContinuitySuspend, nil)

	if _, err := d.selectUpstreams(t.Context(), "example.test"); !errors.Is(err, resolver.ErrResolverUnavailable) {
		t.Fatalf("DNS available during suspend: %v", err)
	}

	d.handleContinuity(t.Context(), nil, idle.ContinuityCoverageLost, nil)

	if _, err := d.selectUpstreams(t.Context(), "example.test"); !errors.Is(err, resolver.ErrResolverUnavailable) {
		t.Fatalf("coverage loss reopened suspended DNS: %v", err)
	}

	d.handleContinuity(t.Context(), nil, idle.ContinuityGap, nil)

	if _, _, available := d.tracker.Snapshot(); available {
		t.Fatal("refreshed DNS without any running guests")
	}

	after, err := d.selectUpstreams(t.Context(), "example.test")
	if err != nil || after.Generation <= before.Generation {
		t.Fatalf("DNS failed to recover on first dependent use: %+v, %v", after, err)
	}
}
