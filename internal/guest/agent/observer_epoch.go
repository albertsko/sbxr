package agent

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// /run/sbxr survives agent restarts but not guest reboots.
const observerEpochFile = "high-water"

type observerSources struct {
	proxy    uint64
	unitGaps uint64
}

type observerEpochs struct {
	dir     string
	gate    chan struct{}
	current uint64
	sources observerSources
}

func newObserverEpochs(dir string) *observerEpochs {
	return &observerEpochs{
		dir:     filepath.Join(dir, "observer-epoch"),
		gate:    make(chan struct{}, 1),
		current: 0,
		sources: observerSources{},
	}
}

func (e *observerEpochs) begin(ctx context.Context) error {
	select {
	case e.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for observer inventory: %w", ctx.Err())
	}
}

func (e *observerEpochs) end() { <-e.gate }

// assign runs under the collection gate. Lock the directory, not the epoch
// inode: publishing a new high-water mark atomically replaces that inode.
func (e *observerEpochs) assign(sources observerSources) (uint64, error) {
	if sources.proxy == 0 {
		return 0, errors.New("missing proxy observer")
	}

	return e.allocate(sources)
}

// Serve reserves its incarnation before accepting requests. Its first complete
// source tuple can use that reservation without a second disk write.
func (e *observerEpochs) allocate(sources observerSources) (uint64, error) {
	createErr := os.Mkdir(e.dir, 0o700)
	if createErr != nil && !errors.Is(createErr, os.ErrExist) {
		return 0, fmt.Errorf("create guest observer directory: %w", createErr)
	}

	dir, err := os.Open(e.dir)
	if err != nil {
		return 0, fmt.Errorf("open guest observer directory: %w", err)
	}

	defer func() { _ = dir.Close() }()

	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return 0, fmt.Errorf("lock guest observer directory: %w", err)
	}

	path := filepath.Join(e.dir, observerEpochFile)

	high, err := readObserverEpoch(path)
	if err != nil && (createErr != nil || !errors.Is(err, os.ErrNotExist)) {
		return 0, err
	}

	if e.current != 0 && high != e.current {
		return 0, errors.New("guest observer superseded or high-water mark lost")
	}

	if high != 0 && e.current == high && (sources == e.sources || e.sources.proxy == 0) {
		e.sources = sources
		return high, nil
	}

	if high == math.MaxUint64 {
		return 0, errors.New("guest observer epoch exhausted")
	}

	next := high + 1
	if err := persistObserverEpoch(dir, path, next); err != nil {
		return 0, err
	}

	e.current, e.sources = next, sources

	return next, nil
}

func readObserverEpoch(path string) (uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("read observer epoch: %w", err)
	}
	defer func() { _ = file.Close() }()

	var b [9]byte

	n, err := io.ReadFull(file, b[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return 0, fmt.Errorf("read observer epoch bytes: %w", err)
	}

	if n != 8 || binary.BigEndian.Uint64(b[:]) == 0 {
		return 0, errors.New("invalid persisted observer epoch")
	}

	return binary.BigEndian.Uint64(b[:]), nil
}

func persistObserverEpoch(dir *os.File, path string, value uint64) error {
	tmp, err := os.CreateTemp(dir.Name(), ".observer-epoch-*")
	if err != nil {
		return fmt.Errorf("create observer epoch: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()

	var b [8]byte
	binary.BigEndian.PutUint64(b[:], value)

	_, err = tmp.Write(b[:])
	if err == nil {
		err = tmp.Sync()
	}

	if err := errors.Join(err, tmp.Close()); err != nil {
		return fmt.Errorf("write observer epoch: %w", err)
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace observer epoch: %w", err)
	}

	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync guest observer directory: %w", err)
	}

	return nil
}
