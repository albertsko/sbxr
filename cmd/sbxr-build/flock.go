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

	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()

	retry := time.NewTicker(10 * time.Millisecond)
	defer retry.Stop()

	for {
		err := syscall.Flock(*fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}

		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("flock: %w", err)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("flock: %w", ctx.Err())
		case <-retry.C:
		}
	}
}
