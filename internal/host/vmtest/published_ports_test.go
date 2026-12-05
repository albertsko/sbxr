//go:build vm

package vmtest

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/hostapi"
	"github.com/albertsko/sbxr/internal/host/network/link"
	"github.com/albertsko/sbxr/internal/host/network/publish"
	networkstack "github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	publishedGuestPort       uint16 = 19080
	publishedPortTestTimeout        = 5 * time.Second
)

//nolint:paralleltest // One VM test owns the host virtualization resources.
func TestPublishedPortReachesGuest(
	t *testing.T,
) {
	env := loadEnvironment(t)
	workDir := shortVMTempDir(t)
	dataPath := createDataDisk(t, workDir, "published-port-data.ext4")

	keeperFile, vmFile := socketPair(t)
	keeper := startKeeper(t, env, workDir, keeperFile)
	lease := acquireLease(t, keeper.socketPath)

	endpoint, err := link.New(link.Options{LinkAddress: link.GatewayMAC})
	if err != nil {
		t.Fatal(err)
	}

	if err := endpoint.AttachDescriptor(lease.File()); err != nil {
		t.Fatal(err)
	}

	stack, err := networkstack.New(t.Context(), networkstack.Options{
		Link:     endpoint,
		Dialer:   denyPhysicalDialer{},
		Resolver: rejectingResolver{},
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(stack.Close)

	if err := endpoint.SetState(link.StateActive); err != nil {
		t.Fatal(err)
	}

	publisher := publish.New(publish.Options{
		DialGuest: stack.DialGuest,
	})

	t.Cleanup(func() {
		if err := publisher.Close(); err != nil {
			t.Error(err)
		}
	})

	hostSocket := filepath.Join(workDir, guestapi.HostSocketName)

	server, err := hostapi.New(hostapi.Options{
		SocketPath: hostSocket,
		Publisher:  publisher,
	})
	if err != nil {
		t.Fatal(err)
	}

	serverCtx, cancelServer := context.WithCancel(t.Context())
	serverDone := make(chan error, 1)

	go func() {
		serverDone <- server.Serve(serverCtx)
	}()

	t.Cleanup(func() {
		cancelServer()

		if err := server.Close(); err != nil {
			t.Error(err)
		}

		if err := <-serverDone; err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})

	plainListener, plainPort := reservePlainHostPort(t)
	vm := startVM(t, env, vmOptions{
		name:       "published-port",
		dataPath:   dataPath,
		cmdline:    dataInitCmdline,
		netFile:    vmFile,
		hostSocket: hostSocket,
	})
	info := waitForGuest(t, vm)
	assertGuestInfo(t, info)

	// The host test calls the same host.sock unix listener that libkrun exposes to guest vsock port 1025.
	admit := callHostAPI[guestapi.PortsAdmitResponse](
		t,
		hostSocket,
		guestapi.MethodPortsAdmit,
		guestapi.PortsAdmitRequest{
			RequestID: "vm-publish-request",
			Ports: []guestapi.PortRequest{{
				Protocol:          guestapi.PortProtocolTCP,
				ContainerPort:     publishedGuestPort,
				RequestedHostPort: 0,
			}},
		},
	)
	if len(admit.Ports) != 1 {
		t.Fatalf("Ports.Admit returned %d ports, want 1", len(admit.Ports))
	}

	startGuestListeners(t, vm, admit.Ports[0].HostPort, plainPort)

	if err := plainListener.Close(); err != nil {
		t.Fatal(err)
	}

	assertPublishedDialFails(t, plainPort)

	callHostAPI[guestapi.PortsCommitResponse](
		t,
		hostSocket,
		guestapi.MethodPortsCommit,
		guestapi.PortsCommitRequest{
			RequestID:   "vm-publish-request",
			ContainerID: "vm-publish-container",
		},
	)

	assertPublishedVMEcho(t, admit.Ports[0].HostPort)

	callHostAPI[guestapi.PortsReleaseResponse](
		t,
		hostSocket,
		guestapi.MethodPortsRelease,
		guestapi.PortsReleaseRequest{ContainerID: "vm-publish-container"},
	)
	assertPublishedDialFails(t, admit.Ports[0].HostPort)

	collectJournal(t, env, vm, "current")
	shutdownVM(t, vm)
	assertCleanShutdown(t, readConsole(t, vm))

	stack.Close()
	_ = lease.Close() // AttachDescriptor consumed the lease file; Close still releases the owner connection.

	keeper.stop(t)
}

type denyPhysicalDialer struct{}

func (denyPhysicalDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("physical network dialing is denied in the published-port VM test")
}

func reservePlainHostPort(t *testing.T) (net.Listener, uint16) {
	t.Helper()

	var listenConfig net.ListenConfig

	for {
		listener, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}

		_, portText, err := net.SplitHostPort(listener.Addr().String())
		if err != nil {
			_ = listener.Close()

			t.Fatal(err)
		}

		portValue, err := strconv.ParseUint(portText, 10, 16)
		if err != nil {
			_ = listener.Close()

			t.Fatal(err)
		}

		port := uint16(portValue)
		if port != publishedGuestPort {
			t.Cleanup(func() {
				_ = listener.Close()
			})

			return listener, port
		}

		_ = listener.Close()
	}
}

func startGuestListeners(t *testing.T, vm *runningVM, publishedPort, plainPort uint16) {
	t.Helper()

	guestAddress := netip.MustParsePrefix(guestapi.GuestIPv4Prefix).Addr().String()
	publishedAddress := net.JoinHostPort(guestAddress, strconv.Itoa(int(publishedPort)))
	plainAddress := net.JoinHostPort(guestAddress, strconv.Itoa(int(plainPort)))
	command := fmt.Sprintf(`
set -eu
setsid /usr/libexec/sbxr/vm-probe listen %s </dev/null >/tmp/published-listener.log 2>&1 &
setsid /usr/libexec/sbxr/vm-probe listen %s </dev/null >/tmp/plain-listener.log 2>&1 &
for address in %s %s; do
	ready=
	for attempt in $(seq 1 100); do
		if /usr/libexec/sbxr/vm-probe connect "$address"; then
			ready=1
			break
		fi
		sleep 0.05
	done
	test "$ready" = 1
done
`, shellQuote(publishedAddress), shellQuote(plainAddress), shellQuote(publishedAddress), shellQuote(plainAddress))
	requireGuestCommand(t, vm, command)
}

func callHostAPI[Result any](
	t *testing.T,
	socketPath string,
	method guestapi.Method,
	params any,
) Result {
	t.Helper()

	encoded, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}

	dialer := net.Dialer{Timeout: publishedPortTestTimeout}

	conn, err := dialer.DialContext(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(publishedPortTestTimeout)); err != nil {
		t.Fatal(err)
	}

	const requestID = 1
	if err := guestapi.WriteFrame(conn, guestapi.Request{
		ID:     requestID,
		Method: method,
		Params: jsontext.Value(encoded),
	}); err != nil {
		t.Fatal(err)
	}

	var response guestapi.Response
	if err := guestapi.ReadFrame(conn, &response); err != nil {
		t.Fatal(err)
	}

	if response.ID != requestID {
		t.Fatalf("%s response ID = %d, want %d", method, response.ID, requestID)
	}

	if response.Error != nil {
		t.Fatalf("%s response error = %s: %s", method, response.Error.Code, response.Error.Message)
	}

	var result Result
	if err := json.Unmarshal(response.Result, &result, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}

	return result
}

func assertPublishedVMEcho(t *testing.T, port uint16) {
	t.Helper()

	dialer := net.Dialer{Timeout: publishedPortTestTimeout}

	conn, err := dialer.DialContext(
		t.Context(),
		"tcp4",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(publishedPortTestTimeout)); err != nil {
		t.Fatal(err)
	}

	payload := []byte("physical-host-to-real-guest")
	if _, err := conn.Write(payload); err != nil {
		t.Fatal(err)
	}

	response := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, response); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(response, payload) {
		t.Fatalf("guest echo = %q, want %q", response, payload)
	}
}

func assertPublishedDialFails(t *testing.T, port uint16) {
	t.Helper()

	dialer := net.Dialer{Timeout: 200 * time.Millisecond}

	conn, err := dialer.DialContext(
		t.Context(),
		"tcp4",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))),
	)
	if err == nil {
		_ = conn.Close()

		t.Fatalf("physical host reached unadmitted guest port %d", port)
	}
}
