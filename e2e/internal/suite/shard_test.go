package suite_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/suite"
)

type step struct {
	name  string
	shard string
}

const (
	core        = "core"
	egress      = "egress"
	shellResize = "shell_resize"
)

func TestSelect(t *testing.T) {
	t.Parallel()

	steps := []step{
		{"initialize", ""},
		{shellResize, core},
		{"egress_golden_path", egress},
		{"golden_path", core},
		{"remove_leaves_nothing", ""},
	}
	for _, tc := range []struct {
		name string
		want []step
	}{
		{"", steps},
		{core, []step{steps[0], steps[1], steps[3], steps[4]}},
		{egress, []step{steps[0], steps[2], steps[4]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := suite.Select(steps, shardOf, nameOf, tc.name)
			if err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(got, tc.want) {
				t.Fatalf("Select(%q) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestSelectUnknownShard(t *testing.T) {
	t.Parallel()

	_, err := suite.Select([]step{{"a", egress}, {"b", core}}, shardOf, nameOf, "missing")
	if err == nil || !strings.Contains(err.Error(), "core, egress") {
		t.Fatalf("unknown shard error = %v, want known shards core, egress", err)
	}
}

func TestEveryStepBelongsToExactlyOneShard(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"unassigned", []step{{shellResize, ""}}},
		{"duplicate", []step{{shellResize, core}, {shellResize, egress}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := suite.Select(tc.steps, shardOf, nameOf, ""); err == nil {
				t.Fatal("invalid step assignment accepted")
			}
		})
	}
}

func TestSelectOrdersBoundarySteps(t *testing.T) {
	t.Parallel()

	steps := []step{{"remove_leaves_nothing", ""}, {"a", core}, {"initialize", ""}}

	got, err := suite.Select(steps, shardOf, nameOf, core)
	if err != nil {
		t.Fatal(err)
	}

	want := []step{steps[2], steps[1], steps[0]}
	if !slices.Equal(got, want) {
		t.Fatalf("Select = %v, want %v", got, want)
	}
}

func shardOf(value step) string { return value.shard }
func nameOf(value step) string  { return value.name }
