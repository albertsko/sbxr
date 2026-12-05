package suite

import (
	"fmt"
	"slices"
	"strings"
)

// PackageGroup validates the shard before any VM setup.
func PackageGroup(shard string) (string, error) {
	if shard == "" {
		return "all", nil
	}

	if shard == Helpers {
		return Helpers, nil
	}

	if slices.Contains(Shards(), shard) {
		return "suite", nil
	}

	return "", fmt.Errorf("unknown e2e shard %q (known shards: %s)", shard,
		strings.Join(append(Shards(), Helpers), ", "))
}
