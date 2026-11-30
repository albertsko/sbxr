// Package measurement defines acceptance and recipe rules for the physical memory gate.
package measurement

const (
	// HardLimitBytes is the exclusive upper bound on median physical memory growth.
	// Decision 0012 W1 raises it from 576 MiB for v0.1.0.
	HardLimitBytes = 768 << 20
	TraceProbe     = "trace"
	Order8Probe    = "order-8"
)

// BelowHardLimit reports whether median growth meets the physical memory gate.
func BelowHardLimit(growth int64) bool { return growth < HardLimitBytes }

// NeedsReclaimCounters reports whether to collect reclaim counters for recipe.
func NeedsReclaimCounters(recipe string) bool {
	return recipe == TraceProbe || recipe == "drop-cache" || recipe == Order8Probe
}
