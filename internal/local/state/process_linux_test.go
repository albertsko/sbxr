//go:build linux

package state

import "testing"

func TestParseLinuxStartTime(t *testing.T) {
	t.Parallel()

	const stat = "123 (name with ) parenthesis) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 4242 21"

	got, err := parseLinuxStartTime(stat)
	if err != nil {
		t.Fatal(err)
	}

	if got != 4242 {
		t.Fatalf("parseLinuxStartTime() = %d, want 4242", got)
	}
}
