package config

import (
	"fmt"
	"strings"
)

// UnifiedDiff returns a unified diff that replaces before with after.
func UnifiedDiff(path string, before, after []byte) string {
	if string(before) == string(after) {
		return ""
	}

	beforeLines := splitDiffLines(before)
	afterLines := splitDiffLines(after)

	var diff strings.Builder
	fmt.Fprintf(&diff, "--- %s\n", path)
	fmt.Fprintf(&diff, "+++ %s\n", path)
	fmt.Fprintf(&diff, "@@ -1,%d +1,%d @@\n", len(beforeLines), len(afterLines))

	for _, line := range beforeLines {
		fmt.Fprintf(&diff, "-%s\n", line)
	}

	for _, line := range afterLines {
		fmt.Fprintf(&diff, "+%s\n", line)
	}

	return diff.String()
}

func splitDiffLines(data []byte) []string {
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil
	}

	return strings.Split(text, "\n")
}
