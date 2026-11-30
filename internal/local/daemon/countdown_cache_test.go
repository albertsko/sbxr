package daemon

import (
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/idle"
)

func TestCountdownCacheAdvisory(t *testing.T) {
	t.Parallel()

	var busy, first idle.LifecycleState

	busy.Phase = idle.PhaseBusy
	first.Phase = idle.PhaseCountdown
	first.QuietSince = time.Now()
	restarted := first
	restarted.QuietSince = first.QuietSince.Add(time.Second)

	if !newCountdown(busy, first) || !newCountdown(first, restarted) ||
		newCountdown(first, first) || newCountdown(first, busy) {
		t.Fatal("cache advisory must fire only on entry or a restarted quiet interval")
	}
}
