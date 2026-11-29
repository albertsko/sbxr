package power

import (
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestReadClocks(t *testing.T) {
	t.Parallel()

	first, err := ReadClocks()
	if err != nil {
		t.Fatal(err)
	}

	second, err := ReadClocks()
	if err != nil {
		t.Fatal(err)
	}

	if first.Continuous < first.Awake &&
		first.Awake-first.Continuous > first.Uncertainty {
		t.Errorf("first clock sample = %+v, continuous must include awake time", first)
	}

	if second.Continuous < first.Continuous || second.Awake < first.Awake {
		t.Errorf("clock samples regressed: %v", []ClockSample{first, second})
	}
}

func TestTimespecDuration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		value   unix.Timespec
		want    time.Duration
		wantErr bool
	}{
		{
			name:  "valid",
			value: unix.Timespec{Sec: 2, Nsec: 3},
			want:  2*time.Second + 3*time.Nanosecond,
		},
		{
			name:    "negative",
			value:   unix.Timespec{Sec: -1},
			wantErr: true,
		},
		{
			name:    "invalid nanoseconds",
			value:   unix.Timespec{Nsec: int64(time.Second)},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := timespecDuration(test.value)
			if (err != nil) != test.wantErr {
				t.Fatalf("timespecDuration() error = %v, wantErr %t", err, test.wantErr)
			}

			if got != test.want {
				t.Errorf("timespecDuration() = %s, want %s", got, test.want)
			}
		})
	}
}
