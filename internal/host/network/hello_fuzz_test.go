package network

import (
	"bytes"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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

		conn, peer := helloFuzzPair(t)
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		peer.SetDeadline(time.Now().Add(10 * time.Second))

		done := make(chan error, 1)

		go func() {
			defer peer.CloseWrite()

			_, writeErr := peer.Write(wire)
			done <- writeErr
		}()

		replayConn, _, err := peekClientHello(conn)
		if err != nil {
			t.Fatal(err)
		}

		replayConn.SetReadDeadline(time.Now().Add(10 * time.Second))

		actual, err := io.ReadAll(replayConn)
		if err != nil || !bytes.Equal(actual, wire) {
			t.Fatalf("production replay differs: %v", err)
		}

		if err := <-done; err != nil {
			t.Fatal(err)
		}

		if len(wire) <= 65536 {
			_ = parseClientHello(wire)
		}
	})
}

func helloFuzzPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()

	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	var connections [2]*net.UnixConn

	for i, fd := range descriptors {
		file := os.NewFile(uintptr(fd), "hello-fuzz")
		conn, connErr := net.FileConn(file)
		file.Close()

		if connErr != nil {
			t.Fatal(connErr)
		}

		t.Cleanup(func() { conn.Close() })

		connections[i] = conn.(*net.UnixConn)
	}

	return connections[0], connections[1]
}
