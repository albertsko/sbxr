package creds

import (
	"bytes"
	"maps"
	"time"
)

type cacheEntry struct {
	revision  string
	value     []byte
	expiresAt time.Time
}

type cacheState map[string]cacheEntry

func cacheLookup(state cacheState, name, revision string, now time.Time) ([]byte, bool) {
	entry, ok := state[name]
	if !ok || entry.revision != revision || !now.Before(entry.expiresAt) {
		return nil, false
	}

	return bytes.Clone(entry.value), true
}

func cacheAfterSuccess(
	state cacheState,
	name string,
	revision string,
	value []byte,
	now time.Time,
	ttl time.Duration,
) cacheState {
	next := cloneCache(state)
	if ttl <= 0 {
		delete(next, name)
		return next
	}

	next[name] = cacheEntry{
		revision:  revision,
		value:     bytes.Clone(value),
		expiresAt: now.Add(ttl),
	}

	return next
}

func cacheAfterReplace(
	state cacheState,
	revisions map[string]string,
	now time.Time,
) cacheState {
	next := make(cacheState, len(revisions))
	for name, revision := range revisions {
		entry, ok := state[name]
		if !ok || entry.revision != revision || !now.Before(entry.expiresAt) {
			continue
		}

		entry.value = bytes.Clone(entry.value)
		next[name] = entry
	}

	return next
}

func cloneCache(state cacheState) cacheState {
	next := maps.Clone(state)
	if next == nil {
		next = make(cacheState)
	}

	for name, entry := range next {
		entry.value = bytes.Clone(entry.value)
		next[name] = entry
	}

	return next
}

func wipeCache(state cacheState) {
	for name, entry := range state {
		clear(entry.value)
		delete(state, name)
	}
}
