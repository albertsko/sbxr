package daemon

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/albertsko/sbxr/internal/host/network/resolver"
)

func TestContinuityDNSOverride(t *testing.T) {
	t.Parallel()

	d := newEffectiveDNS()
	first := netip.MustParseAddrPort("127.0.0.1:5301")
	second := netip.MustParseAddrPort("127.0.0.1:5302")
	d.SetOverride([]netip.AddrPort{first}, true)

	before, err := d.selectUpstreams(t.Context(), "example.test")
	if err != nil || len(before.Servers) != 1 || before.Servers[0] != first {
		t.Fatalf("initial selection = %+v, %v", before, err)
	}

	d.SetOverride([]netip.AddrPort{second}, true)
	if _, err := d.tracker.Select("example.test"); !errors.Is(err, resolver.ErrResolverUnavailable) {
		t.Fatalf("previous bindings not invalidated: %v", err)
	}

	after, err := d.selectUpstreams(t.Context(), "example.test")
	if err != nil || after.Generation <= before.Generation || len(after.Servers) != 1 || after.Servers[0] != second {
		t.Fatalf("changed selection = %+v, %v", after, err)
	}
}
