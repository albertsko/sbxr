package resolver

import (
	"net/netip"
	"slices"
	"sync"
	"time"
)

const (
	maxBindingEntries = 8192
	maxBindingTTL     = time.Hour
)

type bindingKey struct {
	name string
	addr netip.Addr
}

type binding struct {
	expires time.Time
	used    uint64
}

type bindingStore struct {
	mu         sync.Mutex
	clock      func() time.Time
	max        int
	sequence   uint64
	generation Generation
	entries    map[bindingKey]binding
}

func newBindingStore(clock func() time.Time, maxEntries int) *bindingStore {
	store := new(bindingStore)

	store.clock = clock
	store.max = maxEntries
	store.entries = make(map[bindingKey]binding, maxEntries)

	return store
}

func (s *bindingStore) add(names []string, addresses []netip.Addr, ttl time.Duration) {
	s.addForGeneration(0, names, addresses, ttl)
}

func (s *bindingStore) addForGeneration(
	generation Generation,
	names []string,
	addresses []netip.Addr,
	ttl time.Duration,
) bool {
	ttl = min(ttl, maxBindingTTL)
	if ttl <= 0 {
		return s.ensureGeneration(generation)
	}

	now := s.clock()
	expires := now.Add(ttl)

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.ensureGenerationLocked(generation) {
		return false
	}

	s.removeExpiredLocked(now)

	for _, name := range names {
		for _, addr := range addresses {
			key := bindingKey{name: name, addr: addr.Unmap()}
			s.sequence++
			s.entries[key] = binding{expires: expires, used: s.sequence}

			for len(s.entries) > s.max {
				s.evictLocked()
			}
		}
	}

	return true
}

func (s *bindingStore) namesFor(addr netip.Addr) []string {
	now := s.clock()

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.namesForLocked(addr, now)
}

func (s *bindingStore) namesForGeneration(
	generation Generation,
	addr netip.Addr,
) []string {
	now := s.clock()

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.generation != generation {
		return nil
	}

	return s.namesForLocked(addr, now)
}

func (s *bindingStore) namesForLocked(addr netip.Addr, now time.Time) []string {
	s.removeExpiredLocked(now)

	names := make([]string, 0)

	for key, item := range s.entries {
		if key.addr != addr {
			continue
		}

		names = append(names, key.name)
		s.sequence++
		item.used = s.sequence
		s.entries[key] = item
	}

	slices.Sort(names)

	return names
}

func (s *bindingStore) bound(name string, addr netip.Addr) bool {
	now := s.clock()
	key := bindingKey{name: name, addr: addr}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.boundLocked(key, now)
}

func (s *bindingStore) boundForGeneration(
	generation Generation,
	name string,
	addr netip.Addr,
) bool {
	now := s.clock()
	key := bindingKey{name: name, addr: addr}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.generation != generation {
		return false
	}

	return s.boundLocked(key, now)
}

func (s *bindingStore) boundLocked(key bindingKey, now time.Time) bool {
	s.removeExpiredLocked(now)

	item, ok := s.entries[key]
	if ok {
		s.sequence++
		item.used = s.sequence
		s.entries[key] = item
	}

	return ok
}

func (s *bindingStore) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()

	clear(s.entries)
}

func (s *bindingStore) ensureGeneration(generation Generation) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.ensureGenerationLocked(generation)
}

func (s *bindingStore) ensureGenerationLocked(generation Generation) bool {
	if generation == 0 {
		return s.generation == 0
	}

	if generation < s.generation {
		return false
	}

	if generation == s.generation {
		return true
	}

	clear(s.entries)
	s.generation = generation

	return true
}

func (s *bindingStore) currentGeneration() Generation {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.generation
}

func (s *bindingStore) removeExpiredLocked(now time.Time) {
	for key, item := range s.entries {
		if item.expires.After(now) {
			continue
		}

		delete(s.entries, key)
	}
}

func (s *bindingStore) evictLocked() {
	var (
		oldestKey  bindingKey
		oldestUsed uint64
	)

	found := false
	for key, item := range s.entries {
		if found && item.used >= oldestUsed {
			continue
		}

		oldestKey = key
		oldestUsed = item.used
		found = true
	}

	if found {
		delete(s.entries, oldestKey)
	}
}
