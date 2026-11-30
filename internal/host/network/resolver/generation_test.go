package resolver

import (
	"errors"
	"math"
	"net/netip"
	"slices"
	"sync"
	"testing"
)

const testPrivateDomain = "private.test"

func TestTrackerGenerationAndSelection(t *testing.T) {
	t.Parallel()

	defaultServer := netip.MustParseAddrPort("192.0.2.1:53")
	scopedServer := netip.MustParseAddrPort("192.0.2.2:53")
	overrideServer := netip.MustParseAddrPort("192.0.2.3:53")
	config := Configuration{
		Default: []netip.AddrPort{defaultServer},
		Scoped: []Scope{{
			Domains: []string{"PRIVATE.TEST.", testPrivateDomain},
			Servers: []netip.AddrPort{scopedServer},
			Order:   0,
		}},
		Override:    []netip.AddrPort{{}},
		OverrideSet: false,
	}
	tracker := NewTracker()

	generation, changed, err := tracker.Update(config)
	if err != nil {
		t.Fatal(err)
	}

	if generation != 1 || !changed {
		t.Errorf("first update = (%d, %t), want (1, true)", generation, changed)
	}

	config.Default[0] = overrideServer
	config.Scoped[0].Domains[0] = "mutated.test"

	selection, err := tracker.Select("host." + testPrivateDomain)
	if err != nil {
		t.Fatal(err)
	}

	if selection.Generation != generation {
		t.Errorf("selection generation = %d, want %d", selection.Generation, generation)
	}

	if !slices.Equal(selection.Servers, []netip.AddrPort{scopedServer}) {
		t.Errorf("scoped servers = %v, want %v", selection.Servers, scopedServer)
	}

	snapshot, _, available := tracker.Snapshot()
	if !available {
		t.Fatal("tracker is unavailable after a successful update")
	}

	generation, changed, err = tracker.Update(snapshot)
	if err != nil {
		t.Fatal(err)
	}

	if generation != 1 || changed {
		t.Errorf("identical update = (%d, %t), want (1, false)", generation, changed)
	}

	snapshot.OverrideSet = true
	snapshot.Override = []netip.AddrPort{overrideServer}

	generation, changed, err = tracker.Update(snapshot)
	if err != nil {
		t.Fatal(err)
	}

	if generation != 2 || !changed {
		t.Errorf("override update = (%d, %t), want (2, true)", generation, changed)
	}

	selection, err = tracker.Select("host." + testPrivateDomain)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(selection.Servers, []netip.AddrPort{overrideServer}) {
		t.Errorf("override servers = %v, want %v", selection.Servers, overrideServer)
	}

	generation, changed, err = tracker.Update(Configuration{
		Default: []netip.AddrPort{defaultServer},
		Scoped: []Scope{{
			Domains: []string{"other.test"},
			Servers: []netip.AddrPort{defaultServer},
			Order:   0,
		}},
		Override:    []netip.AddrPort{overrideServer},
		OverrideSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if generation != 2 || changed {
		t.Errorf("inactive physical change = (%d, %t), want (2, false)", generation, changed)
	}
}

func TestTrackerUnavailableAndRecoveryAdvanceGeneration(t *testing.T) {
	t.Parallel()

	tracker := NewTracker()
	config := Configuration{
		Default: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:53")},
	}

	_, _, err := tracker.Update(config)
	if err != nil {
		t.Fatal(err)
	}

	generation, changed, err := tracker.MarkUnavailable()
	if err != nil {
		t.Fatal(err)
	}

	if generation != 2 || !changed {
		t.Errorf("unavailable = (%d, %t), want (2, true)", generation, changed)
	}

	if _, err := tracker.Select("example.test"); !errors.Is(err, ErrResolverUnavailable) {
		t.Fatalf("Select() error = %v, want ErrResolverUnavailable", err)
	}

	generation, changed, err = tracker.MarkUnavailable()
	if err != nil {
		t.Fatal(err)
	}

	if generation != 2 || changed {
		t.Errorf("repeated unavailable = (%d, %t), want (2, false)", generation, changed)
	}

	generation, changed, err = tracker.Update(config)
	if err != nil {
		t.Fatal(err)
	}

	if generation != 3 || !changed {
		t.Errorf("recovery = (%d, %t), want (3, true)", generation, changed)
	}
}

func TestTrackerSelectionUsesLowestScopeOrder(t *testing.T) {
	t.Parallel()

	firstServer := netip.MustParseAddrPort("192.0.2.1:53")
	preferredServer := netip.MustParseAddrPort("192.0.2.2:53")
	tracker := NewTracker()

	_, _, err := tracker.Update(Configuration{
		Default: nil,
		Scoped: []Scope{
			{
				Domains: []string{"private.test"},
				Servers: []netip.AddrPort{firstServer},
				Order:   100,
			},
			{
				Domains: []string{"private.test"},
				Servers: []netip.AddrPort{preferredServer},
				Order:   50,
			},
		},
		Override:    nil,
		OverrideSet: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	selection, err := tracker.Select("host.private.test")
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(selection.Servers, []netip.AddrPort{preferredServer}) {
		t.Errorf("servers = %v, want %v", selection.Servers, preferredServer)
	}
}

func TestTrackerRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()

	tests := []Configuration{
		{Default: []netip.AddrPort{{}}},
		{Default: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:0")}},
		{
			Scoped: []Scope{{
				Domains: []string{"not a domain"},
				Servers: nil,
				Order:   0,
			}},
		},
		{
			Scoped: []Scope{{
				Domains: []string{"example.test"},
				Servers: nil,
				Order:   -1,
			}},
		},
	}

	for _, config := range tests {
		tracker := NewTracker()

		generation, changed, err := tracker.Update(config)
		if err == nil {
			t.Errorf("Update(%+v) succeeded, want an error", config)
		}

		if generation == 0 || !changed {
			t.Errorf("invalid update state = (%d, %t), want nonzero changed generation", generation, changed)
		}

		if _, err := tracker.Select("example.test"); !errors.Is(err, ErrResolverUnavailable) {
			t.Errorf("Select() error = %v, want ErrResolverUnavailable", err)
		}
	}
}

func TestTrackerGenerationExhaustionFailsClosed(t *testing.T) {
	t.Parallel()

	tracker := NewTracker()
	tracker.generation = Generation(math.MaxUint64)
	tracker.known = true
	tracker.available = true

	_, _, err := tracker.MarkUnavailable()
	if !errors.Is(err, ErrGenerationExhausted) {
		t.Fatalf("MarkUnavailable() error = %v, want ErrGenerationExhausted", err)
	}

	if _, err := tracker.Select("example.test"); !errors.Is(err, ErrResolverUnavailable) {
		t.Fatalf("Select() error = %v, want ErrResolverUnavailable", err)
	}
}

func TestTrackerConcurrentUpdateAndSelect(t *testing.T) {
	t.Parallel()

	tracker := NewTracker()
	first := Configuration{
		Default: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:53")},
	}
	second := Configuration{
		Default: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.2:53")},
	}

	if _, _, err := tracker.Update(first); err != nil {
		t.Fatal(err)
	}

	var wait sync.WaitGroup
	for range 16 {
		wait.Go(func() {
			for range 100 {
				if _, _, err := tracker.Update(first); err != nil {
					t.Error(err)
				}

				if _, _, err := tracker.Update(second); err != nil {
					t.Error(err)
				}
			}
		})
		wait.Go(func() {
			for range 100 {
				if _, err := tracker.Select("example.test"); err != nil {
					t.Error(err)
				}
			}
		})
	}

	wait.Wait()
}

func FuzzTrackerConfiguration(f *testing.F) {
	f.Add("example.test", "192.0.2.1:53", false)
	f.Add("not a domain", "not-an-address", true)

	f.Fuzz(func(t *testing.T, domain, serverText string, override bool) {
		server, err := netip.ParseAddrPort(serverText)
		if err != nil {
			server = netip.AddrPort{}
		}

		config := Configuration{
			Default: []netip.AddrPort{server},
			Scoped: []Scope{{
				Domains: []string{domain},
				Servers: []netip.AddrPort{server},
				Order:   0,
			}},
			Override:    []netip.AddrPort{server},
			OverrideSet: override,
		}
		tracker := NewTracker()

		generation, _, err := tracker.Update(config)
		if err != nil {
			return
		}

		if generation == 0 {
			t.Fatal("Update() returned reserved generation zero")
		}

		selection, err := tracker.Select(domain)
		if err != nil {
			t.Fatal(err)
		}

		if selection.Generation != generation {
			t.Fatalf("Select() generation = %d, want %d", selection.Generation, generation)
		}
	})
}
