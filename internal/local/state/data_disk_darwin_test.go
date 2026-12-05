package state

import (
	"math"
	"testing"
)

func TestDataDiskDevice(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		device int32
		want   uint64
	}{
		{name: "positive", device: 7, want: 7},
		{name: "zero", device: 0, want: 0},
		{name: "negative one", device: -1, want: 4294967295},
		{name: "minimum int32", device: math.MinInt32, want: 2147483648},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := dataDiskDevice(test.device); got != test.want {
				t.Fatalf("dataDiskDevice(%d) = %d, want %d", test.device, got, test.want)
			}
		})
	}
}
