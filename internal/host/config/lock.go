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
	if err := s.installed(name); err != nil {
		return nil, err
	}

	dir, err := os.Open(s.Dir(name))
	if err != nil {
		return nil, fmt.Errorf("open VM %q: %w", name, err)
	}

	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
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

// Running reports lock contention, including brief exclusive edits.
func (s Store) Running(name string) (bool, error) {
	dir, err := s.Lock(name)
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
