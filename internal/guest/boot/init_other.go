//go:build !linux

package boot

import (
	"errors"
	"time"
)

// Init is available only on Linux.
func Init() error {
	return errors.New("guest PID 1 requires Linux")
}

// Stop parks forever on unsupported platforms.
func Stop() {
	for {
		time.Sleep(time.Hour)
	}
}
