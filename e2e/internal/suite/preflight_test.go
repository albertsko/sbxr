package suite_test

import (
	"strings"
	"testing"

	"github.com/albertsko/sbxr/e2e/internal/suite"
)

func TestPackageGroup(t *testing.T) {
	t.Parallel()

	const suiteGroup = "suite"

	for _, tc := range []struct {
		shard string
		want  string
	}{
		{"", "all"},
		{suite.Core, suiteGroup},
		{suite.Egress, suiteGroup},
		{suite.Lifecycle, suiteGroup},
		{suite.Recovery, suiteGroup},
		{suite.Helpers, suite.Helpers},
	} {
		t.Run(tc.want+"/"+tc.shard, func(t *testing.T) {
			t.Parallel()

			got, err := suite.PackageGroup(tc.shard)
			if err != nil || got != tc.want {
				t.Fatalf("PackageGroup(%q) = %q, %v, want %q", tc.shard, got, err, tc.want)
			}
		})
	}
}

func TestPackageGroupRejectsUnknown(t *testing.T) {
	t.Parallel()

	_, err := suite.PackageGroup("cor")
	if err == nil || !strings.Contains(err.Error(), "core, egress, lifecycle, recovery, helpers") {
		t.Fatalf("unknown shard error = %v, want known shard names", err)
	}
}
