package network

import (
	"os"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	gvstack "gvisor.dev/gvisor/pkg/tcpip/stack"
)

func TestEndpointWireContract(t *testing.T) {
	t.Parallel()

	endpoint := testEndpoint(t)
	if got := endpoint.MTU(); got != IPMTU {
		t.Fatalf("MTU = %d, want %d", got, IPMTU)
	}

	if got := endpoint.MaxHeaderLength(); got != 14 {
		t.Fatalf("maximum header length = %d, want 14", got)
	}

	if got := endpoint.LinkAddress(); got != GatewayMAC {
		t.Fatalf("link address = %s, want %s", got, GatewayMAC)
	}

	capabilities := endpoint.Capabilities()

	offloads := gvstack.CapabilityTXChecksumOffload | gvstack.CapabilityRXChecksumOffload
	if capabilities&offloads != 0 {
		t.Fatalf("offload capabilities = %b, want none", capabilities&offloads)
	}
}

func TestEndpointCountsOversizeFrames(t *testing.T) {
	t.Parallel()
	host, peer := linkSocketPair(t)

	endpoint, err := newEndpoint(host)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(endpoint.Close)

	if _, err := peer.Write(make([]byte, MaxFrameSize+1)); err != nil {
		t.Fatal(err)
	}

	linkWaitFor(t, func() bool { return endpoint.Stats().InboundDrops.Oversize == 1 })

	if got := endpoint.Stats().ReceivedFrames; got != 1 {
		t.Fatalf("received frames = %d, want 1", got)
	}
}

func testEndpoint(t *testing.T) *Endpoint {
	t.Helper()

	host, _ := linkSocketPair(t)

	endpoint, err := newEndpoint(host)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(endpoint.Close)

	return endpoint
}

func linkSocketPair(t *testing.T) (*os.File, *os.File) {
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

func linkWaitFor(t *testing.T, condition func() bool) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for condition")
		}

		runtime.Gosched()
	}
}
