package guestclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"
)

// CancelWithRetry sends an idempotent cancellation at most three times within five seconds.
// send must honor its context, which also bounds each attempt to 1.5 seconds.
func CancelWithRetry(parent context.Context, send func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()

	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("cancel guest request: %w", err)
		}

		request, cancelRequest := context.WithTimeout(ctx, 1500*time.Millisecond)
		err := send(request)

		cancelRequest()

		if err == nil {
			return nil
		}

		if ctx.Err() != nil {
			return fmt.Errorf("cancel guest request: %w", errors.Join(err, ctx.Err()))
		}

		if attempt == 3 || !retryCancel(err) {
			return fmt.Errorf("cancel guest request after %d attempts: %w", attempt, err)
		}

		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("cancel guest request: %w", errors.Join(err, ctx.Err()))
		case <-timer.C:
		}
	}
}

func retryCancel(err error) bool {
	var operation *net.OpError
	if errors.As(err, &operation) && operation.Op == "dial" {
		return true
	}

	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return true
	}

	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}
