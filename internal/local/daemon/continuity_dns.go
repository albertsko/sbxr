package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"

	"github.com/albertsko/sbxr/internal/host/network/resolver"
)

// The lock serializes physical reads and publication so an older read cannot win.
type effectiveDNS struct {
	mu         sync.Mutex
	tracker    *resolver.Tracker
	override   []netip.AddrPort
	overridden bool
	suspended  bool
	running    map[*host]struct{}
}

func newEffectiveDNS() *effectiveDNS {
	return &effectiveDNS{
		mu: sync.Mutex{}, tracker: resolver.NewTracker(), override: nil, overridden: false,
		suspended: false, running: make(map[*host]struct{}),
	}
}

func (d *effectiveDNS) SetOverride(servers []netip.AddrPort, overridden bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.overridden == overridden && slices.Equal(d.override, servers) {
		return
	}

	d.override = slices.Clone(servers)
	d.overridden = overridden
	// Invalidate bindings before returning, not on the next client query.
	_, _, _ = d.tracker.MarkUnavailable()
}

func (d *effectiveDNS) selectUpstreams(ctx context.Context, name string) (resolver.Selection, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	refreshErr := d.refreshLocked(ctx)
	selection, selectErr := d.tracker.Select(name)

	return selection, errors.Join(refreshErr, selectErr)
}

func (d *effectiveDNS) refreshLocked(ctx context.Context) error {
	if d.suspended {
		return resolver.ErrResolverUnavailable
	}

	config := resolver.Configuration{Default: nil, Scoped: nil, Override: d.override, OverrideSet: d.overridden}
	if !d.overridden {
		physical, err := readPhysicalDNS(ctx)
		if err != nil {
			_, _, markErr := d.tracker.MarkUnavailable()

			return errors.Join(err, markErr)
		}

		config.Default = physical.Default
		for _, scope := range physical.Scoped {
			config.Scoped = append(config.Scoped, resolver.Scope(scope))
		}
	}

	_, _, err := d.tracker.Update(config)
	if err != nil {
		return fmt.Errorf("publish effective DNS: %w", err)
	}

	return nil
}
