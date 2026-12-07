package guestapi

import (
	"bytes"
	"testing"
)

const clockSeedBoot = "boot"

func FuzzClockSampleRequest(f *testing.F) {
	fuzzClockFrame(f, ClockSampleRequest{BootID: clockSeedBoot, Token: "token", Nonce: "nonce"})
}

func FuzzClockSampleResponse(f *testing.F) {
	fuzzClockFrame(f, ClockSampleResponse{BootID: clockSeedBoot, Nonce: "nonce", UnixNano: 1})
}

func fuzzClockFrame[T comparable](f *testing.F, sample T) {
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
