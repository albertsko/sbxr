package guestapi

import (
	"bytes"
	"testing"
)

func FuzzShellScopesFrame(f *testing.F) {
	var seed bytes.Buffer
	if err := WriteFrame(&seed, ShellScopesResponse{Populated: 2}); err != nil {
		f.Fatal(err)
	}

	f.Add(seed.Bytes())
	f.Add([]byte{0, 0, 0, 2, '{', '}'})
	f.Fuzz(func(t *testing.T, frame []byte) {
		var first ShellScopesResponse
		if err := ReadFrame(bytes.NewReader(frame), &first); err != nil {
			return
		}

		var encoded bytes.Buffer
		if err := WriteFrame(&encoded, first); err != nil {
			t.Fatal(err)
		}

		var second ShellScopesResponse
		if err := ReadFrame(&encoded, &second); err != nil || second != first {
			t.Fatalf("round trip: got %+v, %v; want %+v", second, err, first)
		}
	})
}
