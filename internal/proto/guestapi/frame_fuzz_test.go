package guestapi

import (
	"bytes"
	"testing"
)

func FuzzFrameCodec(f *testing.F) {
	var seed bytes.Buffer
	if err := WriteFrame(&seed, Hello{
		Version: ProtocolVersion,
		Stream:  StreamControl,
	}); err != nil {
		f.Fatal(err)
	}

	f.Add(seed.Bytes())
	f.Add([]byte{})
	f.Add([]byte{0, 0, 0, 2, '{', '}'})

	f.Fuzz(func(t *testing.T, framed []byte) {
		var hello Hello
		if err := ReadFrame(bytes.NewReader(framed), &hello); err != nil {
			return
		}

		var encoded bytes.Buffer
		if err := WriteFrame(&encoded, hello); err != nil {
			t.Fatal(err)
		}

		var decoded Hello
		if err := ReadFrame(&encoded, &decoded); err != nil {
			t.Fatal(err)
		}

		if decoded != hello {
			t.Fatalf("second round trip = %#v, want %#v", decoded, hello)
		}
	})
}
