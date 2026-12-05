package suite_test

import (
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/suite"
)

func TestShardRegistry(t *testing.T) {
	t.Parallel()

	registry := suite.Registry()

	full, err := suite.Select(registry, registryShard, registryName, "")
	if err != nil {
		t.Fatal(err)
	}

	counts := make(map[string]int)

	for _, shard := range suite.Shards() {
		selected, selectErr := suite.Select(registry, registryShard, registryName, shard)
		if selectErr != nil {
			t.Fatal(selectErr)
		}

		if len(selected) < 3 || selected[0].Name != initialize ||
			selected[len(selected)-1].Name != removeLeavesNothing {
			t.Fatalf("shard %q has missing boundaries or no ordinary steps: %v", shard, selected)
		}

		for _, entry := range selected[1 : len(selected)-1] {
			counts[entry.Name]++
		}
	}

	for _, entry := range full[1 : len(full)-1] {
		if counts[entry.Name] != 1 {
			t.Errorf("step %q occurs in %d shards, want one", entry.Name, counts[entry.Name])
		}
	}

	if len(counts) != len(full)-2 {
		t.Fatalf("shard union has %d steps, full registry has %d", len(counts), len(full)-2)
	}
}

func TestRegistryRejectsMisspelledShard(t *testing.T) {
	t.Parallel()

	registry := suite.Registry()
	registry[1].Shard = "cor"

	_, err := suite.Select(registry, registryShard, registryName, "core")
	if err == nil || !strings.Contains(err.Error(), "cor") {
		t.Fatalf("misspelled assignment error = %v", err)
	}
}

func TestSelectMissingInitialize(t *testing.T) {
	t.Parallel()

	registry := suite.Registry()

	_, err := suite.Select(registry[1:], registryShard, registryName, "core")
	if err == nil || !strings.Contains(err.Error(), initialize) {
		t.Fatalf("missing initialization error = %v", err)
	}
}

func TestSelectMissingRemoval(t *testing.T) {
	t.Parallel()

	registry := suite.Registry()

	_, err := suite.Select(registry[:len(registry)-1], registryShard, registryName, "core")
	if err == nil || !strings.Contains(err.Error(), removeLeavesNothing) {
		t.Fatalf("missing removal error = %v", err)
	}
}

func registryShard(entry suite.Step) string { return entry.Shard }
func registryName(entry suite.Step) string  { return entry.Name }
