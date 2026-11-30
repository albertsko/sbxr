//go:build !linux

package agent

import (
	"errors"
	"time"
)

func clockBootTime() (time.Duration, error) { return 0, errors.ErrUnsupported }
func setClockRealtime(int64) error          { return errors.ErrUnsupported }
