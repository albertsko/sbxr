package creds

import (
	"testing"
	"time"
)

func TestCacheTransitionsUseExplicitCompletionTime(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := cacheAfterSuccess(nil, testCredentialName, "r1", []byte("secret"), now, 5*time.Minute)

	value, ok := cacheLookup(state, testCredentialName, "r1", now.Add(5*time.Minute-time.Nanosecond))
	if !ok || string(value) != "secret" {
		t.Fatalf("cache before expiry = %q, %t, want secret, true", value, ok)
	}

	value[0] = 'X'

	again, ok := cacheLookup(state, testCredentialName, "r1", now.Add(time.Minute))
	if !ok || string(again) != "secret" {
		t.Fatalf("cache after caller mutation = %q, %t, want secret, true", again, ok)
	}

	if _, ok := cacheLookup(state, testCredentialName, "r1", now.Add(5*time.Minute)); ok {
		t.Error("cache served a value at its exact expiry")
	}

	if _, ok := cacheLookup(state, testCredentialName, "r2", now); ok {
		t.Error("cache served a value for another revision")
	}
}

func TestCacheReplacementRetainsOnlyCurrentUnexpiredRevisions(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := cacheAfterSuccess(nil, "keep", "r1", []byte("keep"), now, 5*time.Minute)
	state = cacheAfterSuccess(state, "changed", "r1", []byte("changed"), now, 5*time.Minute)
	state = cacheAfterSuccess(state, "expired", "r1", []byte("expired"), now, time.Minute)

	next := cacheAfterReplace(
		state,
		map[string]string{"keep": "r1", "changed": "r2", "expired": "r1", "added": "r1"},
		now.Add(2*time.Minute),
	)

	if len(next) != 1 {
		t.Fatalf("replacement cache entries = %d, want 1", len(next))
	}

	value, ok := cacheLookup(next, "keep", "r1", now.Add(2*time.Minute))
	if !ok || string(value) != "keep" {
		t.Fatalf("retained cache = %q, %t, want keep, true", value, ok)
	}

	if value, ok := cacheLookup(state, "changed", "r1", now); !ok || string(value) != "changed" {
		t.Fatal("pure replacement mutated its input state")
	}
}

func TestCacheZeroTTLDoesNotStore(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	state := cacheAfterSuccess(nil, testCredentialName, "r1", []byte("secret"), now, 0)
	if len(state) != 0 {
		t.Fatalf("zero-TTL cache entries = %d, want 0", len(state))
	}
}
