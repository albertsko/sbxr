package network

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func link(t *testing.T) (*Ethernet, *os.File) {
	t.Helper()

	host, vm, err := NewEthernet()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		host.Close()
		vm.Close()
	})

	if err := host.conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	return host, vm
}

func TestEthernetWireFormat(t *testing.T) {
	t.Parallel()

	host, vm := link(t)
	frame := bytes.Repeat([]byte{0xab}, 1514)

	wire := append([]byte{0, 0, 5, 0xea}, frame...)
	if _, err := vm.Write(bytes.Repeat(wire, 2)); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		got, err := host.ReadFrame()
		if err != nil || !bytes.Equal(got, frame) {
			t.Fatalf("read %d bytes, err %v, want one Ethernet frame", len(got), err)
		}
	}

	if err := host.WriteFrame(frame); err != nil {
		t.Fatal(err)
	}

	if err := host.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := io.ReadAll(vm)
	if err != nil || !bytes.Equal(got, wire) {
		t.Fatalf("received %d bytes, err %v, want length followed by frame", len(got), err)
	}
}

func TestEthernetInvalidLength(t *testing.T) {
	t.Parallel()

	for _, wire := range [][]byte{{0, 0, 0, 0}, {0, 0, 0, 13}, {0, 1, 0, 15}, {255, 255, 255, 255}} {
		host, vm := link(t)
		if _, err := vm.Write(wire); err != nil {
			t.Fatal(err)
		}

		vm.Close()

		if _, err := host.ReadFrame(); err == nil || errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("did not reject length %x before reading payload: %v", wire, err)
		}
	}

	host, vm := link(t)
	for _, size := range []int{0, 13, maxFrame + 1} {
		if err := host.WriteFrame(make([]byte, size)); err == nil {
			t.Fatalf("accepted frame length %d", size)
		}
	}

	host.Close()
	checkEmpty(t, vm)
}

func TestEthernetTruncatedFrame(t *testing.T) {
	t.Parallel()

	for _, wire := range [][]byte{{0, 0}, {0, 0, 0, 14}, {0, 0, 0, 14, 1}} {
		host, vm := link(t)
		if _, err := vm.Write(wire); err != nil {
			t.Fatal(err)
		}

		vm.Close()

		if _, err := host.ReadFrame(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("read %x: %v, want unexpected EOF", wire, err)
		}
	}
}

func TestEthernetDiscard(t *testing.T) {
	t.Parallel()

	host, vm := link(t)

	if _, err := vm.Write(append([]byte{0, 0, 0, 14}, make([]byte, 14)...)); err != nil {
		t.Fatal(err)
	}

	if err := unix.Shutdown(int(vm.Fd()), unix.SHUT_WR); err != nil {
		t.Fatal(err)
	}

	if err := host.Discard(); err != nil {
		t.Fatal(err)
	}

	host.Close()
	checkEmpty(t, vm)
}

func checkEmpty(t *testing.T, vm *os.File) {
	t.Helper()

	got, err := io.ReadAll(vm)
	if err != nil || len(got) != 0 {
		t.Fatalf("received %d bytes, err %v, want clean EOF", len(got), err)
	}
}
