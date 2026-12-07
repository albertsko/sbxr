package network_test

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/vm"
)

func TestStaticNetwork(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)
	// A connected UDP socket selects the host's default-route source without sending traffic.
	probe, err := (&net.Dialer{}).DialContext(t.Context(), "udp", "192.0.2.1:9")
	if err != nil {
		t.Fatal(err)
	}

	address := probe.LocalAddr().(*net.UDPAddr).IP.String()
	probe.Close()

	tcp, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(address, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()

	udp, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", net.JoinHostPort(address, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()

	go func() {
		conn, err := tcp.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		data := make([]byte, 4)
		if _, err := conn.Read(data); err == nil {
			_, _ = conn.Write([]byte("pong"))
		}
	}()
	go func() {
		data := make([]byte, 4)

		_, peer, err := udp.ReadFrom(data)
		if err == nil {
			_, _ = udp.WriteTo([]byte("pong"), peer)
		}
	}()

	ref, shutdown := fixture.WorkloadImage(t, "network", tcp.Addr().String(), udp.LocalAddr().String())
	host.MustRun(t, "vm", "create", "network", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	shutdown()
	editVMConfig(t, host, "network", func(config *vm.Config) { config.Egress.Mode = allMode })
	host.StopOnCleanup(t, "network")
	host.MustRun(t, "vm", "start", "network")

	deadline := time.Now().Add(25 * time.Second)

	var console []byte
	for time.Now().Before(deadline) {
		console, err = os.ReadFile(filepath.Join(host.State, "vms", "network", "console.log"))
		if err != nil {
			t.Fatal(err)
		}

		if strings.Contains(string(console), "NETWORK OK") {
			host.MustRun(t, "vm", "stop", "network")
			return
		}

		if strings.Contains(string(console), "NETWORK ERROR") {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	t.Fatalf("static network check failed:\n%s", console)
}
