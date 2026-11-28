package link

import (
	"encoding/binary"
	"os"
	"testing"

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
	peer := os.NewFile(uintptr(descriptors[1]), "backpressure-peer")

	t.Cleanup(func() {
		_ = peer.Close()
	})

	if err := endpoint.AttachDescriptor(host); err != nil {
		t.Fatal(err)
	}

	endpoint.raw.mu.RLock()

	if err := endpoint.raw.attachment.conn.SetWriteBuffer(1024); err != nil {
		endpoint.raw.mu.RUnlock()
		t.Fatal(err)
	}

	endpoint.raw.mu.RUnlock()

	if err := endpoint.SetState(StateActive); err != nil {
		t.Fatal(err)
	}

	frame := maximumIPv4Frame()

	for range 10_000 {
		packetOptions := gvstack.PacketBufferOptions{}
		packetOptions.Payload = buffer.MakeWithData(frame)
		packet := gvstack.NewPacketBuffer(packetOptions)

		var packets gvstack.PacketBufferList
		packets.PushBack(packet)

		_, writeErr := endpoint.raw.WritePackets(packets)

		packet.DecRef()

		if writeErr == nil {
			continue
		}

		if _, ok := writeErr.(*tcpip.ErrNoBufferSpace); !ok {
			t.Fatalf("WritePackets() error = %s, want no buffer space", writeErr)
		}

		if got := endpoint.Stats().OutboundDrops.QueueFull; got == 0 {
			t.Fatal("queue-full drop was not counted")
		}

		return
	}

	t.Fatal("outbound queue did not apply backpressure")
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
