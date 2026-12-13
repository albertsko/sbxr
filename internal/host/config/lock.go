package config

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// Lock reserves the installed VM. Keep the returned file open for the entire
// operation, including guest shutdown and disk cleanup.
func (s Store) Lock(name string) (*os.File, error) {
	return s.lock(name, unix.LOCK_EX)
}

// LockForExport excludes owners, edits and removal but allows state probes.
// The exporter must also lock disk.raw exclusively to exclude other exports.
func (s Store) LockForExport(name string) (*os.File, error) {
	return s.lock(name, unix.LOCK_SH)
}

func (s Store) lock(name string, mode int) (*os.File, error) {
	if err := s.installed(name); err != nil {
		return nil, err
	}

	dir, err := os.Open(s.Dir(name))
	if err != nil {
		return nil, fmt.Errorf("open VM %q: %w", name, err)
	}

	if err := unix.Flock(int(dir.Fd()), mode|unix.LOCK_NB); err != nil {
		return nil, fmt.Errorf("cannot lock VM %q (running or busy): %w", name, errors.Join(err, dir.Close()))
	}

	// A remove and reinstall may have replaced the directory before flock.
	locked, lockErr := dir.Stat()
	current, pathErr := os.Lstat(s.Dir(name))

	if lockErr != nil || pathErr != nil || !os.SameFile(locked, current) {
		return nil, errors.Join(fmt.Errorf("VM %q changed while locking", name), lockErr, pathErr, dir.Close())
	}

	return dir, nil
}

// Running detects exclusive owners, including startup and brief edits, but not exports.
func (s Store) Running(name string) (bool, error) {
	return s.contended(name, unix.LOCK_SH)
}

// Busy reports whether a start would conflict with any reservation.
func (s Store) Busy(name string) (bool, error) {
	return s.contended(name, unix.LOCK_EX)
}

func (s Store) contended(name string, mode int) (bool, error) {
	dir, err := s.lock(name, mode)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true, nil
	}

	if err != nil {
		return false, err
	}

	if err := dir.Close(); err != nil {
		return false, fmt.Errorf("release VM %q: %w", name, err)
	}

	return false, nil
}
