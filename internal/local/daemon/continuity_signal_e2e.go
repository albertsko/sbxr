//go:build sbxr_e2e

package daemon

import (
	"os"
	"os/signal"
	"syscall"
)

func continuityResumeSignals() (<-chan os.Signal, func()) {
	events := make(chan os.Signal, 1)
	signal.Notify(events, syscall.SIGUSR2)

	return events, func() { signal.Stop(events) }
}
