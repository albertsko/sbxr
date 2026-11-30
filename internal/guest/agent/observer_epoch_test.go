package agent

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestObserverEpochOrdering(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	epochs := newObserverEpochs(dir)

	reserved, err := epochs.allocate(observerSources{})
	if err != nil {
		t.Fatal(err)
	}

	initial := observeTestEpoch(t, epochs, 3, 0)

	gap := observeTestEpoch(t, epochs, 3, 1) // Legacy XOR: 3 -> 1.
	if initial != reserved || initial == 0 || gap <= initial || observeTestEpoch(t, epochs, 3, 1) != gap {
		t.Fatal("a unit gap must advance the epoch once")
	}

	proxy := observeTestEpoch(t, epochs, 1, 0) // Same legacy XOR as (3, 1).
	if proxy <= gap {
		t.Fatal("simultaneous source changes collided")
	}

	restarted := newObserverEpochs(dir)
	if after := observeTestEpoch(t, restarted, 1, 0); after <= proxy {
		t.Fatal("agent restart reused its predecessor's epoch")
	}

	if got, err := epochs.assign(observerSources{proxy: 3, unitGaps: 2}); err == nil || got != 0 {
		t.Fatal("superseded agent allocated a new wire epoch")
	}
}

func TestObserverEpochFailures(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		data []byte
	}{
		{name: "truncated", data: []byte{1}},
		{name: "zero", data: make([]byte, 8)},
		{name: "exhausted", data: binary.BigEndian.AppendUint64(nil, math.MaxUint64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()

			epochs := newObserverEpochs(dir)
			if err := os.Mkdir(epochs.dir, 0o700); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(filepath.Join(epochs.dir, observerEpochFile), tc.data, 0o600); err != nil {
				t.Fatal(err)
			}

			if value, err := epochs.assign(observerSources{proxy: 3, unitGaps: 0}); err == nil || value != 0 {
				t.Fatal("invalid persistence yielded a wire epoch")
			}
		})
	}
}

func TestObserverCollectionGate(t *testing.T) {
	t.Parallel()

	epochs := newObserverEpochs(t.TempDir())
	if err := epochs.begin(t.Context()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)
	go func() { done <- epochs.begin(ctx) }()

	cancel()

	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal("a second inventory entered the active observation")
	}

	epochs.end()

	if err := epochs.begin(t.Context()); err != nil {
		t.Fatal(err)
	}

	epochs.end()
}

func TestLostObserverFileNeverResetsCounter(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	epochs := newObserverEpochs(dir)
	observeTestEpoch(t, epochs, 1, 0)

	if err := os.Remove(filepath.Join(epochs.dir, observerEpochFile)); err != nil {
		t.Fatal(err)
	}

	for _, owner := range []*observerEpochs{epochs, newObserverEpochs(dir)} {
		if got, err := owner.assign(observerSources{proxy: 1, unitGaps: 0}); err == nil || got != 0 {
			t.Fatal("lost high-water mark reused an issued epoch")
		}
	}
}

func observeTestEpoch(t *testing.T, epochs *observerEpochs, proxy, gaps uint64) uint64 {
	t.Helper()

	if err := epochs.begin(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer epochs.end()

	value, err := epochs.assign(observerSources{proxy: proxy, unitGaps: gaps})
	if err != nil {
		t.Fatal(err)
	}

	return value
}
