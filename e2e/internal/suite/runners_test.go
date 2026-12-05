package suite_test

import (
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/suite"
)

const firstRunner = "first"

func TestValidateRunners(t *testing.T) {
	t.Parallel()

	registry := []suite.Step{{Name: firstRunner, Shard: suite.Core}, {Name: "second", Shard: suite.Egress}}
	runners := map[string]int{firstRunner: 1, "second": 2}

	if err := suite.ValidateRunners(registry, runners); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRunnersRejectsExtraRunner(t *testing.T) {
	t.Parallel()

	registry := []suite.Step{{Name: firstRunner, Shard: suite.Core}}
	runners := map[string]int{firstRunner: 1, "unregistered": 2}

	err := suite.ValidateRunners(registry, runners)
	if err == nil || !strings.Contains(err.Error(), "unregistered") {
		t.Fatalf("extra runner error = %v, want unregistered runner", err)
	}
}

func TestValidateRunnersRejectsMissingRunner(t *testing.T) {
	t.Parallel()

	registry := []suite.Step{{Name: firstRunner, Shard: suite.Core}, {Name: "missing", Shard: suite.Egress}}
	runners := map[string]int{firstRunner: 1}

	err := suite.ValidateRunners(registry, runners)
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing runner error = %v, want missing runner", err)
	}
}
