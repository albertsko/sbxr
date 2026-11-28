package link_test

import (
	"errors"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/network/link"
	"golang.org/x/sys/unix"
	gvstack "gvisor.dev/gvisor/pkg/tcpip/stack"
)

func TestEndpointWireContract(t *testing.T) {
	t.Parallel()

	endpoint := newEndpoint(t)
	if got := endpoint.MTU(); got != link.IPMTU {
		t.Fatalf("MTU = %d, want %d", got, link.IPMTU)
	}

	if got := endpoint.MaxHeaderLength(); got != 14 {
		t.Fatalf("maximum header length = %d, want 14", got)
	}

	if got := endpoint.LinkAddress(); got != link.GatewayMAC {
		t.Fatalf("link address = %s, want %s", got, link.GatewayMAC)
	}

	capabilities := endpoint.Capabilities()

	offloads := gvstack.CapabilityTXChecksumOffload | gvstack.CapabilityRXChecksumOffload
	if capabilities&offloads != 0 {
		t.Fatalf("offload capabilities = %b, want none", capabilities&offloads)
	}
}

func TestEndpointClosedDropsAndCountsFrames(t *testing.T) {
	t.Parallel()

	endpoint := newEndpoint(t)

	host, peer := socketPair(t)
	if err := endpoint.AttachDescriptor(host); err != nil {
		t.Fatal(err)
	}

	if _, err := peer.Write(arpFrame()); err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool {
		return endpoint.Stats().InboundDrops.Closed == 1
	})

	if _, err := peer.Write(make([]byte, link.MaxFrameSize+1)); err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool {
		return endpoint.Stats().InboundDrops.Oversize == 1
	})

	stats := endpoint.Stats()
	if stats.ReceivedFrames != 2 {
		t.Fatalf("received frames = %d, want 2", stats.ReceivedFrames)
	}
}

func TestEndpointDetachAndReattachStartsClosed(t *testing.T) {
	t.Parallel()

	endpoint := newEndpoint(t)

	host, _ := socketPair(t)
	if err := endpoint.AttachDescriptor(host); err != nil {
		t.Fatal(err)
	}

	if err := endpoint.SetState(link.StateActive); err != nil {
		t.Fatal(err)
	}

	file, err := endpoint.DetachDescriptor()
	if err != nil {
		t.Fatal(err)
	}

	if endpoint.State() != link.StateClosed {
		t.Fatalf("state after detach = %v, want closed", endpoint.State())
	}

	if endpoint.DescriptorAttached() {
		t.Fatal("descriptor remains attached")
	}

	if err := endpoint.AttachDescriptor(file); err != nil {
		t.Fatal(err)
	}

	if endpoint.State() != link.StateClosed {
		t.Fatalf("state after reattach = %v, want closed", endpoint.State())
	}
}

func TestEndpointRejectsActiveWithoutDescriptor(t *testing.T) {
	t.Parallel()

	endpoint := newEndpoint(t)
	if err := endpoint.SetState(link.StateActive); !errors.Is(err, link.ErrNoDescriptor) {
		t.Fatalf("SetState(active) error = %v, want %v", err, link.ErrNoDescriptor)
	}
}

func newEndpoint(t *testing.T) *link.Endpoint {
	t.Helper()

	endpoint, err := link.New(link.Options{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(endpoint.Close)

	return endpoint
}

func socketPair(t *testing.T) (*os.File, *os.File) {
	t.Helper()

	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	first := os.NewFile(uintptr(descriptors[0]), "unixgram-first")
	second := os.NewFile(uintptr(descriptors[1]), "unixgram-second")

	t.Cleanup(func() {
		_ = first.Close()
		_ = second.Close()
	})

	return first, second
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for condition")
		}

		runtime.Gosched()
	}
}
