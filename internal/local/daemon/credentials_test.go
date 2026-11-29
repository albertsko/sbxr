package daemon

import (
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/network/link"
	"golang.org/x/sys/unix"
)

func TestDialInterceptedSelectsIPv4Transport(t *testing.T) {
	t.Parallel()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	tcpListener, ok := listener.(*net.TCPListener)
	if !ok {
		t.Fatalf("listener type = %T, want *net.TCPListener", listener)
	}

	if err := tcpListener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	destination, err := netip.ParseAddrPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	actor := new(host)
	actor.network = new(networkRuntime)
	actor.network.endpoint = activeCredentialTestEndpoint(t)

	connection, err := actor.dialIntercepted(t.Context(), destination)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()

	accepted, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}

	if err := accepted.Close(); err != nil {
		t.Error(err)
	}
}

func activeCredentialTestEndpoint(t *testing.T) *link.Endpoint {
	t.Helper()

	endpoint, err := link.New(link.Options{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(endpoint.Close)

	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	host, peer := os.NewFile(uintptr(descriptors[0]), "credential-test-host"),
		os.NewFile(uintptr(descriptors[1]), "credential-test-peer")
	if host == nil || peer == nil {
		if host != nil {
			_ = host.Close()
		}

		if peer != nil {
			_ = peer.Close()
		}

		t.Fatal("create credential test socket files")
	}

	t.Cleanup(func() { _ = peer.Close() })

	if err := endpoint.AttachDescriptor(host); err != nil {
		_ = host.Close()

		t.Fatal(err)
	}

	if err := endpoint.SetState(link.StateActive); err != nil {
		t.Fatal(err)
	}

	return endpoint
}
