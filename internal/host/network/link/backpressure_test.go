package link

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	gvstack "gvisor.dev/gvisor/pkg/tcpip/stack"
)

func TestEndpointReturnsBackpressureWhenQueueFills(t *testing.T) {
	t.Parallel()

	endpoint, err := New(Options{QueueDepth: 1})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(endpoint.Close)

	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	host := os.NewFile(uintptr(descriptors[0]), "backpressure-host")
	peerFile := os.NewFile(uintptr(descriptors[1]), "backpressure-peer")

	peerConnection, err := net.FileConn(peerFile)
	_ = peerFile.Close()

	if err != nil {
		t.Fatal(err)
	}

	peer, ok := peerConnection.(*net.UnixConn)
	if !ok {
		_ = peerConnection.Close()
		t.Fatalf("peer connection type = %T, want *net.UnixConn", peerConnection)
	}

	t.Cleanup(func() {
		_ = peer.Close()
	})

	if err := endpoint.AttachDescriptor(host); err != nil {
		t.Fatal(err)
	}

	if err := endpoint.SetState(StateActive); err != nil {
		t.Fatal(err)
	}

	frame := maximumIPv4Frame()
	backpressure := false

	for range 10_000 {
		writeErr := writeTestFrame(endpoint.raw, frame)
		if writeErr == nil {
			continue
		}

		if _, ok := writeErr.(*tcpip.ErrNoBufferSpace); !ok {
			t.Fatalf("WritePackets() error = %s, want no buffer space", writeErr)
		}

		if got := endpoint.Stats().OutboundDrops.QueueFull; got == 0 {
			t.Fatal("queue-full drop was not counted")
		}

		backpressure = true

		break
	}

	if !backpressure {
		t.Fatal("outbound queue did not apply backpressure")
	}

	sentinel := append([]byte(nil), frame...)
	sentinel[len(sentinel)-1] = 1

	received := make(chan error, 1)
	go func() {
		buf := make([]byte, MaxFrameSize)
		for {
			n, readErr := peer.Read(buf)
			if readErr != nil {
				received <- readErr
				return
			}

			if bytes.Equal(buf[:n], sentinel) {
				received <- nil
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()

	for {
		writeErr := writeTestFrame(endpoint.raw, sentinel)
		if writeErr == nil {
			break
		}

		if _, ok := writeErr.(*tcpip.ErrNoBufferSpace); !ok {
			t.Fatalf("WritePackets() recovery error = %s, want no buffer space", writeErr)
		}

		select {
		case <-ctx.Done():
			t.Fatal("outbound queue did not recover from socket backpressure")
		case <-ticker.C:
		}
	}

	select {
	case err := <-received:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("sentinel frame was not delivered after socket backpressure")
	}
}

func writeTestFrame(endpoint *rawEndpoint, frame []byte) tcpip.Error {
	packetOptions := gvstack.PacketBufferOptions{}
	packetOptions.Payload = buffer.MakeWithData(frame)

	packet := gvstack.NewPacketBuffer(packetOptions)
	defer packet.DecRef()

	var packets gvstack.PacketBufferList
	packets.PushBack(packet)

	_, err := endpoint.WritePackets(packets)

	return err
}

func maximumIPv4Frame() []byte {
	frame := make([]byte, MaxFrameSize)
	copy(frame[0:6], []byte(GatewayMAC))
	copy(frame[6:12], []byte(GuestMAC))
	binary.BigEndian.PutUint16(frame[12:14], etherTypeIPv4)
	frame[14] = 0x45
	binary.BigEndian.PutUint16(frame[16:18], IPMTU)

	return frame
}
