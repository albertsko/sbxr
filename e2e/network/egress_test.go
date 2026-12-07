package network_test

import (
	"encoding/json/v2"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
)

const hostnameMode = "hostnames"

//nolint:paralleltest // Linux cases share the controlled resolved link.
func TestGuestEgressModes(t *testing.T) {
	host := fixture.NewVM(t)

	probe, err := (&net.Dialer{}).DialContext(t.Context(), echoUDP, "192.0.2.1:9")
	if err != nil {
		t.Fatal(err)
	}

	address := probe.LocalAddr().(*net.UDPAddr).IP.String()
	probe.Close()

	tcp, udp := startEchoes(t, address)
	if runtime.GOOS == dnsLinux {
		requireDNSLink(t)
		startGuestDNSServer(t, "192.0.2.53:1053", address)
	}

	ref, shutdown := fixture.WorkloadImage(t)
	defer shutdown()

	for _, mode := range []string{hostnameMode, "all", "none"} {
		host.MustRun(t, "vm", "create", mode, "--image", ref, "--disk-gib", "1", "--memory-mib", "256")

		if mode != hostnameMode {
			setEgress(t, host, mode, mode)
		}

		host.StopOnCleanup(t, mode)
		host.MustRun(t, "vm", "start", mode)

		for transport, destination := range map[string]string{"tcp": tcp, echoUDP: udp} {
			guestEcho(t, host, mode, transport, destination, mode == "all")
		}

		if mode == hostnameMode {
			t.Run("controlled_dns_grant", func(t *testing.T) {
				if runtime.GOOS != dnsLinux {
					t.Skip("DNS-allow step requires Linux SBXR_DNS_LINK controlled resolved fixture")
				}

				guestEgressDNS(t, host, mode, "echo.sbxr-e2e.internal.", address)
				guestEcho(t, host, mode, "tcp", tcp, true)
				guestEcho(t, host, mode, echoUDP, udp, true)
			})
			host.MustRun(t, "vm", "create", "second", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
			host.StopOnCleanup(t, "second")
			host.MustRun(t, "vm", "start", "second")
			guestEcho(t, host, "second", "tcp", tcp, false)
			guestEcho(t, host, "second", echoUDP, udp, false)
			host.MustRun(t, "vm", "stop", "second")
		}

		if mode == "none" {
			name, want := "one.one.one.one.", "1.1.1.1"
			if runtime.GOOS == dnsLinux {
				name, want = "echo.sbxr-e2e.internal.", address
			}

			guestEgressDNS(t, host, mode, name, want)
			guestEcho(t, host, mode, "tcp", tcp, false)
			guestEcho(t, host, mode, echoUDP, udp, false)
		}

		host.MustRun(t, "vm", "stop", mode)
	}
}

func setEgress(t *testing.T, host fixture.VM, name, mode string) {
	t.Helper()

	path := filepath.Join(host.State, "vms", name, "vm.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var config vm.Config
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}

	config.Egress.Mode = mode

	data, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func guestEgressDNS(t *testing.T, host fixture.VM, name, question, want string) {
	t.Helper()
	output := host.MustRun(t, "vm", "exec", name, "--", "/workload", "dns", "tcp", "10.200.0.1:53", question, "A")

	answer := decodeGuestDNS(t, output)
	if answer.Rcode != dns.RcodeSuccess || !hasDNSAddress(answer, want) {
		t.Fatalf("DNS answer: %v", answer)
	}
}

func guestEcho(t *testing.T, host fixture.VM, name, transport, destination string, allowed bool) {
	t.Helper()

	nonce := "sbxr-" + name + "-" + transport + "-" + time.Now().Format("150405.000000000")

	output, err := host.Command(t, "vm", "exec", name, "--", "/workload", "egress-echo", transport, destination, nonce)
	if allowed {
		if err != nil || strings.TrimSpace(output) != nonce {
			t.Fatalf("%s %s echo: %v %q, want %q", name, transport, err, output, nonce)
		}

		return
	}

	if err == nil || !strings.Contains(output, "ECHO DENIED") {
		t.Fatalf("%s %s: expected denial, got %v %q", name, transport, err, output)
	}
}

func startEchoes(t *testing.T, address string) (string, string) {
	t.Helper()

	tcp, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(address, "0"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = tcp.Close() })

	udp, err := (&net.ListenConfig{}).ListenPacket(t.Context(), echoUDP, net.JoinHostPort(address, "0"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = udp.Close() })

	go func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}

			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.Copy(conn, conn)
			conn.Close()
		}
	}()
	go func() {
		data := make([]byte, 1024)
		for {
			n, peer, err := udp.ReadFrom(data)
			if err != nil {
				return
			}

			_, _ = udp.WriteTo(data[:n], peer)
		}
	}()

	return tcp.Addr().String(), udp.LocalAddr().String()
}
