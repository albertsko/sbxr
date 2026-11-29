package guestapi

import (
	"bytes"
	"testing"
)

const activitySeedBoot = "boot"

func FuzzUnitActivityFrame(f *testing.F) {
	fuzzActivityFrame(f, UnitActivity{Count: 3, Transient: 1, Changed: 1, Pending: 1})
}

func FuzzEnginePeersFrame(f *testing.F) {
	fuzzActivityFrame(f, EnginePeers{Direct: 1})
}

func FuzzGuestActivityFrame(f *testing.F) {
	var sample GuestActivity

	sample.Version = ActivityVersion
	sample.BootID = activitySeedBoot
	sample.ObserverEpoch = 1
	sample.Sequence = 7
	sample.Reason = ActivityIncomplete
	sample.Counts.Exec = 2
	fuzzActivityFrame(f, sample)
}

func FuzzClockSampleRequest(f *testing.F) {
	fuzzActivityFrame(f, ClockSampleRequest{BootID: activitySeedBoot, Token: "token", Nonce: "nonce"})
}

func FuzzClockSampleResponse(f *testing.F) {
	fuzzActivityFrame(f, ClockSampleResponse{BootID: activitySeedBoot, Nonce: "nonce", UnixNano: 1})
}

func fuzzActivityFrame[T comparable](f *testing.F, sample T) {
	f.Helper()

	var seed bytes.Buffer
	if err := WriteFrame(&seed, sample); err != nil {
		f.Fatal(err)
	}

	f.Add(seed.Bytes())
	f.Fuzz(func(t *testing.T, frame []byte) {
		var first T
		if err := ReadFrame(bytes.NewReader(frame), &first); err != nil {
			return
		}

		var buf bytes.Buffer
		if err := WriteFrame(&buf, first); err != nil {
			t.Fatal(err)
		}

		var second T
		if err := ReadFrame(&buf, &second); err != nil || second != first {
			t.Fatalf("round trip got %+v, %v; want %+v", second, err, first)
		}
	})
}
