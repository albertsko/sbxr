package network

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	gvstack "gvisor.dev/gvisor/pkg/tcpip/stack"
)

func TestEndpointReturnsBackpressureWhenQueueFills(t *testing.T) {
	t.Parallel()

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

	endpoint, err := newEndpoint(host)
	_ = host.Close()

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(endpoint.Close)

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

func TestLinkStartsWithFirstFrame(t *testing.T) {
	t.Parallel()

	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	host := os.NewFile(uintptr(descriptors[0]), "first-frame-host")
	peer := os.NewFile(uintptr(descriptors[1]), "first-frame-peer")

	t.Cleanup(func() { _ = host.Close(); _ = peer.Close() })

	endpoint, err := newEndpoint(host)
	if err != nil {
		t.Fatal(err)
	}

	startClose := closeOwner(t, endpoint)

	if err := host.Close(); err != nil {
		t.Fatal(err)
	}

	dispatcher := &frameDispatcher{frames: make(chan []byte, 1)}
	endpoint.raw.Attach(dispatcher)

	sentFrame := maximumIPv4Frame()
	if _, err := peer.Write(sentFrame); err != nil {
		t.Fatal(err)
	}

	select {
	case firstFrame := <-dispatcher.frames:
		if !bytes.Equal(firstFrame, sentFrame) {
			t.Fatal("first frame differs from sent frame")
		}
	case <-time.After(time.Second):
		t.Fatal("first valid frame was dropped before activation")
	}

	for range 10_000 {
		if writeTestFrame(endpoint.raw, sentFrame) != nil {
			break
		}
	}

	if endpoint.Stats().OutboundDrops.QueueFull == 0 {
		t.Fatal("outbound queue did not fill before close")
	}

	closed := startClose(func() { endpoint.Close(); endpoint.Close() })

	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("closing twice hung with a full queue")
	}
}

// closeOwner closes endpoint at cleanup until the test hands Close to a
// goroutine through the returned function. A Close that hangs after a timed
// failure then cannot block cleanup on the same endpoint.
func closeOwner(t *testing.T, endpoint *Endpoint) func(closeEndpoint func()) <-chan struct{} {
	t.Helper()

	started := false

	t.Cleanup(func() {
		if !started {
			endpoint.Close()
		}
	})

	return func(closeEndpoint func()) <-chan struct{} {
		started = true
		done := make(chan struct{})

		go func() { closeEndpoint(); close(done) }()

		return done
	}
}

type frameDispatcher struct{ frames chan []byte }

func (d *frameDispatcher) DeliverNetworkPacket(_ tcpip.NetworkProtocolNumber, packet *gvstack.PacketBuffer) {
	view := packet.ToView()
	defer view.Release()

	d.frames <- append([]byte(nil), view.AsSlice()...)
}
func (*frameDispatcher) DeliverLinkPacket(tcpip.NetworkProtocolNumber, *gvstack.PacketBuffer) {}

func TestLinkCloseJoinsDispatchWorker(t *testing.T) {
	t.Parallel()

	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	host := os.NewFile(uintptr(descriptors[0]), "join-host")
	peer := os.NewFile(uintptr(descriptors[1]), "join-peer")

	t.Cleanup(func() { _ = host.Close(); _ = peer.Close() })

	endpoint, err := newEndpoint(host)
	if err != nil {
		t.Fatal(err)
	}

	startClose := closeOwner(t, endpoint)

	dispatcher := &heldDispatcher{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(dispatcher.release) })
	t.Cleanup(release)
	endpoint.raw.Attach(dispatcher)

	if _, err := peer.Write(maximumIPv4Frame()); err != nil {
		t.Fatal(err)
	}

	select {
	case <-dispatcher.entered:
	case <-time.After(time.Second):
		t.Fatal("dispatch worker did not enter callback")
	}

	closed := startClose(endpoint.Close)

	select {
	case <-endpoint.raw.attachment.stop:
	case <-time.After(time.Second):
		t.Fatal("Close did not start shutdown")
	}

	select {
	case <-closed:
		t.Fatal("Close returned before the dispatch worker was released")
	case <-time.After(100 * time.Millisecond):
	}

	release()

	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close did not finish after releasing the dispatch worker")
	}
}

type heldDispatcher struct {
	entered chan struct{}
	release chan struct{}
}

func (d *heldDispatcher) DeliverNetworkPacket(tcpip.NetworkProtocolNumber, *gvstack.PacketBuffer) {
	close(d.entered)
	<-d.release
}

func (*heldDispatcher) DeliverLinkPacket(tcpip.NetworkProtocolNumber, *gvstack.PacketBuffer) {}
