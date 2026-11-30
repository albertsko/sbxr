//go:build !sbxr_e2e

package daemon

import "os"

func continuityResumeSignals() (<-chan os.Signal, func()) {
	return nil, func() {}
}
