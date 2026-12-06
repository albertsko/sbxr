package guestdist

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeedVerifiedOffline(t *testing.T) {
	t.Parallel()
	images, dir := fixtures(t, "v1.2.3")

	digest, err := Pack(t.Context(), "v1.2.3", images, dir)
	if err != nil {
		t.Fatal(err)
	}

	store := NewStore(t.TempDir(), t.TempDir())
	if _, err := store.Seed(t.Context(), dir, "sha256:"+strings.Repeat("a", 64)); err == nil {
		t.Fatal("seed accepted different requested digest")
	}

	ref, err := store.Seed(t.Context(), dir, digest)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.Cached(t.Context(), ref); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Ensure(t.Context(), ref); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(store.State, "guest-selection.json")); !os.IsNotExist(err) {
		t.Fatalf("seed changed selection: %v", err)
	}
}

func TestCachedRejectsInvalidIdentity(t *testing.T) {
	t.Parallel()

	store := NewStore(t.TempDir(), t.TempDir())
	if _, err := store.Cached(t.Context(), Ref{}); err == nil {
		t.Fatal("invalid identity accepted")
	}
}
