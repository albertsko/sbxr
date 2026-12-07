package network_test

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
)

const (
	hostnameMode = "hostnames"
	allMode      = "all"
)

//nolint:paralleltest // Linux cases share the controlled resolved link.
func TestGuestEgressModes(t *testing.T) {
	host := fixture.NewVM(t)

	probe, err := (&net.Dialer{}).DialContext(t.Context(), echoUDP, "192.0.2.1:9")
	if err != nil {
		t.Fatal(err)
	}

	address := probe.LocalAddr().(*net.UDPAddr).IP.String()
	probe.Close()

	tcp, udp, receipts := startEchoes(t, address)
	if runtime.GOOS == dnsLinux {
		requireDNSLink(t)
		startGuestDNSServer(t, "192.0.2.53:1053", address)
	}

	ref, shutdown := fixture.WorkloadImage(t)
	defer shutdown()

	for _, mode := range []string{hostnameMode, allMode, "none"} {
		host.MustRun(t, "vm", "create", mode, "--image", ref, "--disk-gib", "1", "--memory-mib", "256")

		if mode != hostnameMode {
			editVMConfig(t, host, mode, func(config *vm.Config) { config.Egress.Mode = mode })
		}

		host.StopOnCleanup(t, mode)
		host.MustRun(t, "vm", "start", mode)

		for transport, destination := range map[string]string{"tcp": tcp, echoUDP: udp} {
			guestEcho(t, host, mode, transport, destination, mode == allMode, receipts)
		}

		if mode == hostnameMode {
			t.Run("controlled_dns_grant", func(t *testing.T) {
				if runtime.GOOS != dnsLinux {
					t.Skip("DNS-allow step requires Linux SBXR_DNS_LINK controlled resolved fixture")
				}

				guestEgressDNS(t, host, mode, "echo.sbxr-e2e.internal.", address)
				guestEcho(t, host, mode, "tcp", tcp, true, receipts)
				guestEcho(t, host, mode, echoUDP, udp, true, receipts)
			})
			host.MustRun(t, "vm", "create", "second", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
			host.StopOnCleanup(t, "second")
			host.MustRun(t, "vm", "start", "second")
			guestEcho(t, host, "second", "tcp", tcp, false, receipts)
			guestEcho(t, host, "second", echoUDP, udp, false, receipts)
			host.MustRun(t, "vm", "stop", "second")
		}

		if mode == "none" {
			name, want := "one.one.one.one.", "1.1.1.1"
			if runtime.GOOS == dnsLinux {
				name, want = "echo.sbxr-e2e.internal.", address
			}

			guestEgressDNS(t, host, mode, name, want)
			guestEcho(t, host, mode, "tcp", tcp, false, receipts)
			guestEcho(t, host, mode, echoUDP, udp, false, receipts)
		}

		host.MustRun(t, "vm", "stop", mode)
	}
}

func editVMConfig(t *testing.T, host fixture.VM, name string, change func(*vm.Config)) {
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

	change(&config)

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

func guestEcho(
	t *testing.T,
	host fixture.VM,
	name, transport, destination string,
	allowed bool,
	receipts *echoReceipts,
) {
	t.Helper()

	nonce := "sbxr-" + name + "-" + transport + "-" + time.Now().Format("150405.000000000")

	if !allowed {
		receipts.forbid(nonce)
	}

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

func startEchoes(t *testing.T, address string) (string, string, *echoReceipts) {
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

	receipts := &echoReceipts{}

	var workers sync.WaitGroup

	t.Cleanup(func() {
		_ = tcp.Close()
		_ = udp.Close()

		workers.Wait()

		if got := receipts.deniedReceived(); len(got) != 0 {
			t.Errorf("forbidden nonces reached host: %v", got)
		}
	})

	workers.Go(func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}

			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

			var data bytes.Buffer

			_, _ = io.Copy(conn, io.TeeReader(conn, &data))
			receipts.record(data.String())
			conn.Close()
		}
	})
	workers.Go(func() {
		data := make([]byte, 1024)
		for {
			n, peer, err := udp.ReadFrom(data)
			if err != nil {
				return
			}

			receipts.record(string(data[:n]))
			_, _ = udp.WriteTo(data[:n], peer)
		}
	})

	return tcp.Addr().String(), udp.LocalAddr().String(), receipts
}

// echoReceipts tracks host delivery independently of the guest reply.
type echoReceipts struct {
	mu        sync.Mutex
	payloads  []string
	forbidden []string
}

func (r *echoReceipts) record(payload string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.payloads = append(r.payloads, payload)
}

func (r *echoReceipts) forbid(nonce string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.forbidden = append(r.forbidden, nonce)
}

func (r *echoReceipts) deniedReceived() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var found []string

	for _, nonce := range r.forbidden {
		if r.receivedLocked(nonce) {
			found = append(found, nonce)
		}
	}

	return found
}

func (r *echoReceipts) received(nonce string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.receivedLocked(nonce)
}

func (r *echoReceipts) receivedLocked(nonce string) bool {
	for _, payload := range r.payloads {
		if strings.Contains(payload, nonce) {
			return true
		}
	}

	return false
}

func TestEchoReceiptsWithoutReply(t *testing.T) {
	t.Parallel()

	tcp, udp, receipts := startEchoes(t, "127.0.0.1")
	for transport, address := range map[string]string{echoTCP: tcp, echoUDP: udp} {
		nonce := "forbidden-" + transport

		conn, err := (&net.Dialer{}).DialContext(t.Context(), transport, address)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := conn.Write([]byte(nonce)); err != nil {
			t.Fatal(err)
		}

		conn.Close()
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && (!receipts.received("forbidden-tcp") || !receipts.received("forbidden-udp")) {
		time.Sleep(time.Millisecond)
	}

	if !receipts.received("forbidden-tcp") || !receipts.received("forbidden-udp") {
		t.Fatal("TCP/UDP delivery was not recorded without reading a reply")
	}
}
