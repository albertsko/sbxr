package network

import (
	"bytes"
	"io"
	"testing"
)

func FuzzClientHelloReplay(f *testing.F) {
	f.Add(helloRecord(helloHandshake(helloSNI(helloTestHost))))
	f.Add([]byte{22, 3, 1, 255, 255})
	f.Add([]byte("GET / HTTP/1.1\r\n\r\n"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, wire []byte) {
		if len(wire) > 128*1024 {
			return
		}

		source := bytes.NewReader(wire)

		captured, hello, _ := captureClientHello(source)
		if len(captured) > 65536 {
			t.Fatalf("capture exceeds 64 KiB: %d", len(captured))
		}

		if hello.valid && (hello.host == "" || hello.ech) {
			t.Fatalf("ineligible hello marked valid: %+v", hello)
		}

		replay, err := io.ReadAll(io.MultiReader(bytes.NewReader(captured), source))
		if err != nil || !bytes.Equal(replay, wire) {
			t.Fatal("capture lost or duplicated bytes")
		}

		if len(wire) <= 65536 {
			_ = parseClientHello(wire)
		}
	})
}
