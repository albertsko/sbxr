package publish_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/network/publish"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	testContainerPort = 18080
	testTimeout       = 5 * time.Second
)

func TestTCPAdmissionCommitRelayAndRelease(t *testing.T) {
	t.Parallel()

	echo := startTCPEcho(t)
	guestDialer := &realGuestDialer{tcpAddress: echo.address()}
	publisher := newPublisher(t, guestDialer.dial)

	admitted := admitOne(t, publisher, "tcp-request", guestapi.PortProtocolTCP, 0)
	guestDialer.expectedPort.Store(uint32(admitted.HostPort))

	if admitted.HostPort < 1024 {
		t.Fatalf("Admit() chose privileged host port %d under the default policy", admitted.HostPort)
	}

	if err := publisher.Commit("tcp-request", "container-a"); err != nil {
		t.Fatal(err)
	}

	active := publisher.Active()
	if len(active) != 1 {
		t.Fatalf("Active() returned %d bindings, want 1", len(active))
	}

	if active[0].ContainerID != "container-a" || active[0].HostPort != admitted.HostPort {
		t.Fatalf("Active() = %+v, want committed host port %d", active[0], admitted.HostPort)
	}

	assertPhysicalTCPEcho(t, "127.0.0.1", admitted.HostPort, []byte("published-tcp"))

	if active[0].IPv6 {
		assertPhysicalTCPEcho(t, "::1", admitted.HostPort, []byte("published-tcp-v6"))
	}

	publisher.Release("container-a")

	if got := publisher.Active(); len(got) != 0 {
		t.Fatalf("Active() after Release() = %+v, want none", got)
	}

	assertTCPDialFails(t, "127.0.0.1", admitted.HostPort)
}

func TestReconcileReleasesAbsentContainersAndKeepsPending(t *testing.T) {
	t.Parallel()

	publisher := newPublisher(t, func(context.Context, string, uint16) (net.Conn, error) {
		return nil, errors.New("guest dialing is not used")
	})

	admitOne(t, publisher, "keep-request", guestapi.PortProtocolTCP, 0)

	if err := publisher.Commit("keep-request", "keep-container"); err != nil {
		t.Fatal(err)
	}

	admitOne(t, publisher, "drop-request", guestapi.PortProtocolTCP, 0)

	if err := publisher.Commit("drop-request", "drop-container"); err != nil {
		t.Fatal(err)
	}

	admitOne(t, publisher, "pending-request", guestapi.PortProtocolTCP, 0)

	publisher.Reconcile([]string{"keep-container"})

	active := publisher.Active()
	if len(active) != 1 || active[0].ContainerID != "keep-container" {
		t.Fatalf("Active() after Reconcile() = %+v, want only keep-container", active)
	}

	if err := publisher.Commit("pending-request", "new-container"); err != nil {
		t.Fatalf("Commit() pending admission after Reconcile(): %v", err)
	}

	active = publisher.Active()
	if len(active) != 2 {
		t.Fatalf("Active() after pending Commit() = %+v, want two containers", active)
	}
}

func TestUDPRelayKeepsClientsSeparate(t *testing.T) {
	t.Parallel()

	echo := startUDPEcho(t)
	guestDialer := &realGuestDialer{udpAddress: echo.address()}

	var active atomic.Int32

	publisher := publish.New(publish.Options{
		DialGuest: guestDialer.dial,
		AcquireActivity: func(kind string) func() {
			if kind != "published_udp" {
				t.Errorf("unexpected activity %q", kind)
			}

			active.Add(1)

			return func() { active.Add(-1) }
		},
	})

	t.Cleanup(func() { _ = publisher.Close() })

	admitted := admitOne(t, publisher, "udp-request", guestapi.PortProtocolUDP, 0)
	guestDialer.expectedPort.Store(uint32(admitted.HostPort))

	if err := publisher.Commit("udp-request", "container-udp"); err != nil {
		t.Fatal(err)
	}

	server := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(admitted.HostPort)))
	first := listenUDPClient(t)
	second := listenUDPClient(t)

	if active.Load() != 0 {
		t.Fatal("bound listener counted before first packet")
	}

	assertUDPEcho(t, first, "udp4", server, []byte("first-client"))
	assertUDPEcho(t, second, "udp4", server, []byte("second-client"))
	assertUDPEcho(t, first, "udp4", server, []byte("first-client-again"))

	if got := active.Load(); got != 2 {
		t.Fatalf("active UDP peers = %d, want 2", got)
	}

	if publisher.Active()[0].IPv6 {
		var listenConfig net.ListenConfig

		ipv6Client, err := listenConfig.ListenPacket(t.Context(), "udp6", "[::1]:0")
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() {
			_ = ipv6Client.Close()
		})

		ipv6Server := net.JoinHostPort("::1", strconv.Itoa(int(admitted.HostPort)))
		assertUDPEcho(t, ipv6Client, "udp6", ipv6Server, []byte("ipv6-client"))
	}

	publisher.Release("container-udp")

	if got := active.Load(); got != 0 {
		t.Fatalf("active UDP peers after release = %d", got)
	}
}

func TestReleaseClosesActiveTCPRelay(t *testing.T) {
	t.Parallel()

	echo := startTCPEcho(t)
	guestDialer := &realGuestDialer{tcpAddress: echo.address()}

	var active atomic.Int32

	publisher := publish.New(publish.Options{
		DialGuest: func(ctx context.Context, network string, port uint16) (net.Conn, error) {
			if active.Load() != 1 {
				t.Error("published TCP activity missing during backend dial")
			}

			return guestDialer.dial(ctx, network, port)
		},
		AcquireActivity: func(kind string) func() {
			if kind != "published_tcp" {
				t.Errorf("unexpected activity %q", kind)
			}

			active.Add(1)

			return func() { active.Add(-1) }
		},
	})

	t.Cleanup(func() { _ = publisher.Close() })

	admitted := admitOne(t, publisher, "active-relay", guestapi.PortProtocolTCP, 0)
	guestDialer.expectedPort.Store(uint32(admitted.HostPort))

	if err := publisher.Commit("active-relay", "active-container"); err != nil {
		t.Fatal(err)
	}

	dialer := net.Dialer{Timeout: testTimeout}

	conn, err := dialer.DialContext(
		t.Context(),
		"tcp4",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(int(admitted.HostPort))),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	payload := []byte("active-before-release")
	if _, err := conn.Write(payload); err != nil {
		t.Fatal(err)
	}

	if _, err := io.ReadFull(conn, make([]byte, len(payload))); err != nil {
		t.Fatal(err)
	}

	publisher.Release("active-container")

	if active.Load() != 0 {
		t.Fatal("TCP relay survived binding release")
	}

	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("active relay remained open after Release()")
	}
}

func TestAdmissionRollsBackEarlierBindings(t *testing.T) {
	t.Parallel()

	var listenConfig net.ListenConfig

	held, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = held.Close()
	})

	heldPort := portOf(t, held.Addr())
	freePort := unusedTCPPort(t)
	echo := startTCPEcho(t)
	publisher := newPublisher(t, (&realGuestDialer{tcpAddress: echo.address()}).dial)

	_, err = publisher.Admit(t.Context(), "atomic", []guestapi.PortRequest{
		{
			Protocol:          guestapi.PortProtocolTCP,
			ContainerPort:     testContainerPort,
			RequestedHostPort: freePort,
		},
		{
			Protocol:          guestapi.PortProtocolTCP,
			ContainerPort:     testContainerPort,
			RequestedHostPort: heldPort,
		},
	})
	assertAdmissionError(t, err, publish.ErrorConflict, "port is already allocated")

	rebound, err := listenConfig.Listen(
		t.Context(),
		"tcp4",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(int(freePort))),
	)
	if err != nil {
		t.Fatalf("first binding was not rolled back: %v", err)
	}

	_ = rebound.Close()
}

func TestRealListenerConflictAndPublisherConflict(t *testing.T) {
	t.Parallel()

	var listenConfig net.ListenConfig

	held, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = held.Close()
	})
	heldPort := portOf(t, held.Addr())

	echo := startTCPEcho(t)
	dialGuest := (&realGuestDialer{tcpAddress: echo.address()}).dial

	first := newPublisher(t, dialGuest)
	_, err = first.Admit(t.Context(), "held", []guestapi.PortRequest{{
		Protocol:          guestapi.PortProtocolTCP,
		ContainerPort:     testContainerPort,
		RequestedHostPort: heldPort,
	}})
	assertAdmissionError(t, err, publish.ErrorConflict, "port is already allocated")

	freePort := unusedTCPPort(t)
	admitOne(t, first, "first-publisher", guestapi.PortProtocolTCP, freePort)

	second := newPublisher(t, dialGuest)
	_, err = second.Admit(t.Context(), "second-publisher", []guestapi.PortRequest{{
		Protocol:          guestapi.PortProtocolTCP,
		ContainerPort:     testContainerPort,
		RequestedHostPort: freePort,
	}})
	assertAdmissionError(t, err, publish.ErrorConflict, "port is already allocated")
}

//nolint:paralleltest // The test intentionally competes for host port 80.
func TestPrivilegedPortPolicyAndHostError(
	t *testing.T,
) {
	echo := startTCPEcho(t)
	dialGuest := (&realGuestDialer{tcpAddress: echo.address()}).dial

	defaultPublisher := newPublisher(t, dialGuest)
	_, err := defaultPublisher.Admit(t.Context(), "default-privileged", []guestapi.PortRequest{{
		Protocol:          guestapi.PortProtocolTCP,
		ContainerPort:     testContainerPort,
		RequestedHostPort: 80,
	}})
	assertAdmissionError(t, err, publish.ErrorPolicyDenied, "denied by sbxr port policy")

	allowedPublisher := publish.New(publish.Options{
		Allow:     []publish.PortRange{mustRange(t, 80, 80)},
		DialGuest: dialGuest,
	})
	t.Cleanup(func() {
		if err := allowedPublisher.Close(); err != nil {
			t.Error(err)
		}
	})

	_, err = allowedPublisher.Admit(t.Context(), "allowed-privileged", []guestapi.PortRequest{{
		Protocol:          guestapi.PortProtocolTCP,
		ContainerPort:     testContainerPort,
		RequestedHostPort: 80,
	}})
	if err != nil {
		assertAdmissionError(t, err, publish.ErrorConflict, "Bind for 127.0.0.1:80 failed")
		return
	}

	allowedPublisher.Abort("allowed-privileged")
}

func TestSetPolicyKeepsExistingBindings(t *testing.T) {
	t.Parallel()

	echo := startTCPEcho(t)
	guestDialer := &realGuestDialer{tcpAddress: echo.address()}
	publisher := newPublisher(t, guestDialer.dial)

	admitted := admitOne(t, publisher, "existing", guestapi.PortProtocolTCP, 0)
	guestDialer.expectedPort.Store(uint32(admitted.HostPort))

	if err := publisher.Commit("existing", "existing-container"); err != nil {
		t.Fatal(err)
	}

	publisher.SetPolicy([]publish.PortRange{}, nil)
	assertPhysicalTCPEcho(t, "127.0.0.1", admitted.HostPort, []byte("still-active"))

	_, err := publisher.Admit(t.Context(), "new", []guestapi.PortRequest{{
		Protocol:          guestapi.PortProtocolTCP,
		ContainerPort:     testContainerPort,
		RequestedHostPort: admitted.HostPort + 1,
	}})
	assertAdmissionError(t, err, publish.ErrorPolicyDenied, "denied by sbxr port policy")
}

func TestPendingAdmissionExpires(t *testing.T) {
	t.Parallel()

	echo := startTCPEcho(t)
	publisher := publish.New(publish.Options{
		DialGuest:        (&realGuestDialer{tcpAddress: echo.address()}).dial,
		AdmissionTimeout: 50 * time.Millisecond,
	})

	t.Cleanup(func() {
		if err := publisher.Close(); err != nil {
			t.Error(err)
		}
	})

	admitted := admitOne(t, publisher, "expires", guestapi.PortProtocolTCP, 0)

	deadline := time.Now().Add(testTimeout)

	var listenConfig net.ListenConfig

	for {
		listener, err := listenConfig.Listen(
			t.Context(),
			"tcp4",
			net.JoinHostPort("127.0.0.1", strconv.Itoa(int(admitted.HostPort))),
		)
		if err == nil {
			_ = listener.Close()
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("admission did not release port %d before timeout: %v", admitted.HostPort, err)
		}

		time.Sleep(10 * time.Millisecond)
	}

	err := publisher.Commit("expires", "too-late")
	assertAdmissionError(t, err, publish.ErrorConflict, "does not exist or expired")
}

func TestAdmissionValidationUsesDockerStyleErrors(t *testing.T) {
	t.Parallel()

	publisher := newPublisher(t, func(context.Context, string, uint16) (net.Conn, error) {
		return nil, errors.New("unexpected dial")
	})

	tests := []struct {
		name    string
		request guestapi.PortRequest
		text    string
	}{
		{
			name: "protocol",
			request: guestapi.PortRequest{
				Protocol:          "sctp",
				ContainerPort:     80,
				RequestedHostPort: 8080,
			},
			text: "protocol",
		},
		{
			name: "container port",
			request: guestapi.PortRequest{
				Protocol:          guestapi.PortProtocolTCP,
				ContainerPort:     0,
				RequestedHostPort: 8080,
			},
			text: "outside 1-65535",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := publisher.Admit(t.Context(), tt.name, []guestapi.PortRequest{tt.request})
			assertAdmissionError(t, err, publish.ErrorInvalid, tt.text)
		})
	}
}

type realGuestDialer struct {
	tcpAddress   string
	udpAddress   string
	expectedPort atomic.Uint32
	dialer       net.Dialer
}

func (d *realGuestDialer) dial(ctx context.Context, network string, port uint16) (net.Conn, error) {
	expectedPort := uint16(d.expectedPort.Load())
	if expectedPort != 0 && port != expectedPort {
		return nil, fmt.Errorf("guest port = %d, want admitted host port %d", port, expectedPort)
	}

	var address string

	switch network {
	case "tcp":
		address = d.tcpAddress
	case "udp":
		address = d.udpAddress
	default:
		return nil, fmt.Errorf("guest network %q is unsupported", network)
	}

	if address == "" {
		return nil, fmt.Errorf("guest %s endpoint is unavailable", network)
	}

	conn, err := d.dialer.DialContext(ctx, network+"4", address)
	if err != nil {
		return nil, fmt.Errorf("dial real guest endpoint: %w", err)
	}

	return conn, nil
}

func newPublisher(
	t *testing.T,
	dialGuest func(context.Context, string, uint16) (net.Conn, error),
) *publish.Publisher {
	t.Helper()

	publisher := publish.New(publish.Options{DialGuest: dialGuest})

	t.Cleanup(func() {
		if err := publisher.Close(); err != nil {
			t.Error(err)
		}
	})

	return publisher
}

func admitOne(
	t *testing.T,
	publisher *publish.Publisher,
	requestID string,
	protocol guestapi.PortProtocol,
	hostPort uint16,
) guestapi.AdmittedPort {
	t.Helper()

	ports, err := publisher.Admit(t.Context(), requestID, []guestapi.PortRequest{{
		Protocol:          protocol,
		ContainerPort:     testContainerPort,
		RequestedHostPort: hostPort,
	}})
	if err != nil {
		t.Fatal(err)
	}

	if len(ports) != 1 {
		t.Fatalf("Admit() returned %d ports, want 1", len(ports))
	}

	return ports[0]
}

func assertAdmissionError(t *testing.T, err error, code publish.ErrorCode, text string) {
	t.Helper()

	if err == nil {
		t.Fatal("admission succeeded, want error")
	}

	if got := publish.CodeOf(err); got != code {
		t.Fatalf("CodeOf(%v) = %q, want %q", err, got, code)
	}

	if !strings.HasPrefix(err.Error(), "driver failed programming external connectivity: ") {
		t.Fatalf("error %q is not Docker-style", err)
	}

	if !strings.Contains(err.Error(), text) {
		t.Fatalf("error %q does not contain %q", err, text)
	}
}

func assertPhysicalTCPEcho(t *testing.T, host string, port uint16, payload []byte) {
	t.Helper()

	dialer := net.Dialer{Timeout: testTimeout}

	conn, err := dialer.DialContext(
		t.Context(),
		"tcp",
		net.JoinHostPort(host, strconv.Itoa(int(port))),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	if _, err := conn.Write(payload); err != nil {
		t.Fatal(err)
	}

	response := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, response); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(response, payload) {
		t.Fatalf("echo = %q, want %q", response, payload)
	}
}

func assertTCPDialFails(t *testing.T, host string, port uint16) {
	t.Helper()

	dialer := net.Dialer{Timeout: 100 * time.Millisecond}

	conn, err := dialer.DialContext(
		t.Context(),
		"tcp",
		net.JoinHostPort(host, strconv.Itoa(int(port))),
	)
	if err == nil {
		_ = conn.Close()

		t.Fatalf("dial to released published port %d succeeded", port)
	}
}

func assertUDPEcho(t *testing.T, client net.PacketConn, network, server string, payload []byte) {
	t.Helper()

	serverAddr, err := net.ResolveUDPAddr(network, server)
	if err != nil {
		t.Fatal(err)
	}

	if err := client.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}

	if _, err := client.WriteTo(payload, serverAddr); err != nil {
		t.Fatal(err)
	}

	response := make([]byte, len(payload))

	n, _, err := client.ReadFrom(response)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(response[:n], payload) {
		t.Fatalf("UDP echo = %q, want %q", response[:n], payload)
	}
}

func listenUDPClient(t *testing.T) net.PacketConn {
	t.Helper()

	var listenConfig net.ListenConfig

	conn, err := listenConfig.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = conn.Close()
	})

	return conn
}

type tcpEchoServer struct {
	listener net.Listener
}

func startTCPEcho(t *testing.T) *tcpEchoServer {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			wg.Go(func() {
				defer conn.Close()

				_, _ = io.Copy(conn, conn)
			})
		}
	})

	t.Cleanup(func() {
		_ = listener.Close()

		wg.Wait()
	})

	return &tcpEchoServer{listener: listener}
}

func (s *tcpEchoServer) address() string {
	return s.listener.Addr().String()
}

type udpEchoServer struct {
	conn net.PacketConn
}

func startUDPEcho(t *testing.T) *udpEchoServer {
	t.Helper()

	var listenConfig net.ListenConfig

	conn, err := listenConfig.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)

		buf := make([]byte, 65535)
		for {
			n, peer, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}

			if _, err := conn.WriteTo(buf[:n], peer); err != nil {
				return
			}
		}
	}()

	t.Cleanup(func() {
		_ = conn.Close()

		<-done
	})

	return &udpEchoServer{conn: conn}
}

func (s *udpEchoServer) address() string {
	return s.conn.LocalAddr().String()
}

func unusedTCPPort(t *testing.T) uint16 {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	port := portOf(t, listener.Addr())
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	return port
}

func portOf(t *testing.T, address net.Addr) uint16 {
	t.Helper()

	_, portText, err := net.SplitHostPort(address.String())
	if err != nil {
		t.Fatal(err)
	}

	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		t.Fatal(err)
	}

	return uint16(port)
}
