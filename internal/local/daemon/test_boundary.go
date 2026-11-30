//go:build !sbxr_e2e

package daemon

import "os"

func reclaimTrace(_ string) *os.File { return nil }

func stage5TestBoundary(_, _ string) {}

func stage5TestSpawn(_ string, _ int) {}
