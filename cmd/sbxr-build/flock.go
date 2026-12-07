package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"syscall"
	"time"
)

func flockCommand(args []string) error {
	flags := flag.NewFlagSet("flock", flag.ContinueOnError)
	flags.SetOutput(io.Discard)

	fd := flags.Int("fd", -1, "inherited lock file descriptor")

	seconds := flags.String("timeout", "120", "maximum wait in seconds")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	wait, err := time.ParseDuration(*seconds + "s")
	if err != nil || wait < 0 || *fd < 0 || flags.NArg() != 0 {
		return errUsage
	}

	return flockUntil(*fd, time.Now().Add(wait), time.Now)
}

func flockUntil(fd int, deadline time.Time, now func() time.Time) error {
	first := true
	for {
		if !first && !now().Before(deadline) {
			return fmt.Errorf("flock: %w", context.DeadlineExceeded)
		}

		first = false

		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}

		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("flock: %w", err)
		}

		remaining := deadline.Sub(now())
		if remaining <= 0 {
			return fmt.Errorf("flock: %w", context.DeadlineExceeded)
		}

		time.Sleep(min(10*time.Millisecond, remaining))
	}
}
