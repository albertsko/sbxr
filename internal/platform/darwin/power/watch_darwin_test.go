package power

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestWatchRegistersAndCleansUp(t *testing.T) { //nolint:paralleltest // The native registration is process-global.
	ctx, cancel := context.WithCancel(t.Context())
	events := make(chan Event, 1)
	done := make(chan error, 1)

	go func() {
		done <- Watch(ctx, func(event Event) {
			select {
			case events <- event:
			default:
			}
		})
	}()

	select {
	case event := <-events:
		if event != EventRefresh {
			t.Fatalf("first event = %s, want %s", event, EventRefresh)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for power registration")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Watch() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for power cleanup")
	}

	powerCallbacks.mu.RLock()
	callbackCount := len(powerCallbacks.handlers)
	powerCallbacks.mu.RUnlock()

	if callbackCount != 0 {
		t.Errorf("registered callbacks after cleanup = %d, want 0", callbackCount)
	}
}

func TestClassifyMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		code uint32
		want messageAction
	}{
		{
			name: "can sleep",
			code: kIOMessageCanSystemSleep,
			want: messageAction{
				event:       0,
				emit:        false,
				acknowledge: true,
			},
		},
		{
			name: "will sleep",
			code: kIOMessageSystemWillSleep,
			want: messageAction{
				event:       EventSuspend,
				emit:        true,
				acknowledge: true,
			},
		},
		{
			name: "powered on",
			code: kIOMessageSystemHasPoweredOn,
			want: messageAction{
				event:       EventResume,
				emit:        true,
				acknowledge: false,
			},
		},
		{
			name: "unrelated",
			code: 1,
			want: messageAction{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := classifyMessage(test.code); got != test.want {
				t.Errorf("classifyMessage(%#x) = %+v, want %+v", test.code, got, test.want)
			}
		})
	}
}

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

func TestScaleMachTicks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		ticks    uint64
		timebase machTimebaseInfo
		want     time.Duration
		wantErr  bool
	}{
		{
			name:     "identity",
			ticks:    42,
			timebase: machTimebaseInfo{numer: 1, denom: 1},
			want:     42 * time.Nanosecond,
		},
		{
			name:     "fraction",
			ticks:    7,
			timebase: machTimebaseInfo{numer: 3, denom: 2},
			want:     10 * time.Nanosecond,
		},
		{
			name:     "overflow",
			ticks:    ^uint64(0),
			timebase: machTimebaseInfo{numer: 2, denom: 1},
			wantErr:  true,
		},
		{
			name:     "zero denominator",
			ticks:    1,
			timebase: machTimebaseInfo{numer: 1, denom: 0},
			wantErr:  true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := scaleMachTicks(test.ticks, test.timebase)
			if (err != nil) != test.wantErr {
				t.Fatalf("scaleMachTicks() error = %v, wantErr %t", err, test.wantErr)
			}

			if got != test.want {
				t.Errorf("scaleMachTicks() = %s, want %s", got, test.want)
			}
		})
	}
}

func TestEventValuesRemainStable(t *testing.T) {
	t.Parallel()

	got := EventValues()
	want := []Event{EventSuspend, EventResume, EventRefresh, EventCoverageLost}

	if !slices.Equal(got, want) {
		t.Errorf("EventValues() = %v, want %v", got, want)
	}
}
