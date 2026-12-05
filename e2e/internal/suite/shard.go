// Package suite selects independent end-to-end workflow shards.
package suite

import (
	"fmt"
	"slices"
	"strings"
)

// Select includes the requested shard and its setup and cleanup steps.
func Select[T any](steps []T, shardOf func(T) string, nameOf func(T) string, shard string) ([]T, error) {
	var first, selected, last []T

	known := Shards()
	seen := make(map[string]bool)

	for _, step := range steps {
		name := nameOf(step)
		if seen[name] {
			return nil, fmt.Errorf("step %q belongs to more than one shard", name)
		}

		seen[name] = true

		switch name {
		case "initialize":
			first = append(first, step)
			continue
		case "remove_leaves_nothing":
			last = append(last, step)
			continue
		}

		group := shardOf(step)
		if group == "" {
			return nil, fmt.Errorf("step %q has no shard", name)
		}

		if !slices.Contains(known, group) {
			return nil, fmt.Errorf("step %q has unknown shard %q", name, group)
		}

		if shard == "" || shard == group {
			selected = append(selected, step)
		}
	}

	if shard != "" && !slices.Contains(known, shard) {
		slices.Sort(known)

		return nil, fmt.Errorf("unknown shard %q (known shards: %s)", shard, strings.Join(known, ", "))
	}

	if len(first) == 0 {
		return nil, fmt.Errorf("missing initialize step")
	}

	if len(last) == 0 {
		return nil, fmt.Errorf("missing remove_leaves_nothing step")
	}

	return append(append(first, selected...), last...), nil
}
