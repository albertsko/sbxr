package network_test

import (
	"context"
	"encoding/hex"
	"encoding/json/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
)

const (
	dnsLinux = "linux"
	echoUDP  = "udp"
)

//nolint:paralleltest // Linux DNS cases share one controlled resolved link.
func TestGuestDNS(t *testing.T) {
	host := fixture.NewVM(t)
	name := "one.one.one.one."
	want := "1.1.1.1"

	var wrongRoute *atomic.Int32

	if runtime.GOOS == dnsLinux {
		requireDNSLink(t)
		startGuestDNSServer(t, "192.0.2.53:1053", "192.0.2.7")
		wrongRoute = startGuestDNSServer(t, "192.0.2.54:1053", "192.0.2.8")

		name, want = "answer.sbxr-e2e.internal.", "192.0.2.7"
	}

	createDNSVM(t, host, "auto")

	for _, destination := range []string{"10.200.0.1:53", "8.8.8.8:53"} {
		for _, transport := range []string{echoUDP, "tcp"} {
			answer := guestDNS(t, host, transport, destination, name, "A")
			if answer.Rcode != dns.RcodeSuccess || !hasDNSAddress(answer, want) {
				t.Fatalf("%s %s: %v", transport, destination, answer)
			}
		}
	}

	large := "google.com."
	if runtime.GOOS == dnsLinux {
		large = "large.sbxr-e2e.internal."
	}

	for _, destination := range []string{"10.200.0.1:53", "8.8.8.8:53"} {
		answer := guestDNS(t, host, echoUDP, destination, large, "TXT")
		if !answer.Truncated {
			t.Fatalf("large UDP answer was not truncated: %v", answer)
		}

		answer = guestDNS(t, host, "tcp", destination, large, "TXT")
		if answer.Truncated || answer.Rcode != dns.RcodeSuccess || len(answer.Answer) == 0 {
			t.Fatalf("TCP retry failed: %v", answer)
		}
	}

	if wrongRoute != nil && wrongRoute.Load() != 0 {
		t.Fatalf("wrong-route DNS queries = %d, want zero", wrongRoute.Load())
	}
}

//nolint:paralleltest // Keep accelerated DNS cases sequential with the shared resolved fixture.
func TestCloudflareMalware(t *testing.T) {
	host := fixture.NewVM(t)
	createDNSVM(t, host, "cloudflare")

	answer := guestDNS(t, host, "tcp", "10.200.0.1:53", "malware.testcategory.com.", "A")
	if answer.Rcode != dns.RcodeSuccess || !hasDNSAddress(answer, "0.0.0.0") {
		t.Fatalf("malware was not blocked: %v", answer)
	}

	control := guestDNS(t, host, "tcp", "10.200.0.1:53", "one.one.one.one.", "A")
	if control.Rcode != dns.RcodeSuccess || !hasDNSAddress(control, "1.1.1.1") {
		t.Fatalf("positive control failed: %v", control)
	}

	output, err := host.Command(t, "vm", "exec", "dns", "--", "/workload", "dns-dial", "0.0.0.0:443")
	if err == nil || !strings.Contains(output, "DIAL DENIED") {
		t.Fatalf("blocked-address dial succeeded or did not run: %v %s", err, output)
	}
}

//nolint:paralleltest // This case changes the dedicated resolved fixture's route.
func TestVPNRouteChange(t *testing.T) {
	host := fixture.NewVM(t)
	if runtime.GOOS != dnsLinux {
		t.Skip("physical Viscosity split/full/search/reconnect profiles are pending milestone evidence")
	}

	link := requireDNSLink(t)
	startGuestDNSServer(t, "192.0.2.53:1053", "192.0.2.53")
	startGuestDNSServer(t, "192.0.2.54:1053", "192.0.2.8")
	tcp, udp := startEchoes(t, "192.0.2.53")
	createDNSVM(t, host, "auto")

	if answer := guestDNS(
		t,
		host,
		"tcp",
		"10.200.0.1:53",
		"before.sbxr-e2e.internal.",
		"A",
	); !hasDNSAddress(
		answer,
		"192.0.2.53",
	) {
		t.Fatalf("initial route: %v", answer)
	}

	guestEcho(t, host, "dns", "tcp", tcp, true)
	guestEcho(t, host, "dns", echoUDP, udp, true)

	setResolvedDNS(t, link, "192.0.2.54:1053")
	t.Cleanup(func() { setResolvedDNS(t, link, "192.0.2.53:1053") })

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		answer := guestDNS(t, host, "tcp", "10.200.0.1:53", "after.sbxr-e2e.internal.", "A")
		if hasDNSAddress(answer, "192.0.2.8") {
			guestEcho(t, host, "dns", "tcp", tcp, false)
			guestEcho(t, host, "dns", echoUDP, udp, false)

			return
		}

		time.Sleep(100 * time.Millisecond)
	}

	t.Fatal("running VM did not adopt the replacement DNS route")
}

func createDNSVM(t *testing.T, host fixture.VM, mode string) {
	t.Helper()
	ref, shutdown := fixture.WorkloadImage(t)
	host.MustRun(t, "vm", "create", "dns", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	shutdown()

	path := filepath.Join(host.State, "vms", "dns", "vm.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var config vm.Config
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}

	config.DNS.Mode = mode

	data, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	host.StopOnCleanup(t, "dns")
	host.MustRun(t, "vm", "start", "dns")
}

func guestDNS(t *testing.T, host fixture.VM, transport, destination, name, qtype string) *dns.Msg {
	t.Helper()
	output := host.MustRun(t, "vm", "exec", "dns", "--", "/workload", "dns", transport, destination, name, qtype)

	return decodeGuestDNS(t, output)
}

func decodeGuestDNS(t *testing.T, output string) *dns.Msg {
	t.Helper()

	wire, err := hex.DecodeString(strings.TrimSpace(output))
	if err != nil {
		t.Fatalf("guest DNS output: %v: %s", err, output)
	}

	answer := new(dns.Msg)
	if err := answer.Unpack(wire); err != nil {
		t.Fatal(err)
	}

	return answer
}

func hasDNSAddress(answer *dns.Msg, want string) bool {
	for _, rr := range answer.Answer {
		if record, ok := rr.(*dns.A); ok && record.A.String() == want {
			return true
		}
	}

	return false
}

func requireDNSLink(t *testing.T) string {
	t.Helper()

	link := os.Getenv("SBXR_DNS_LINK")
	if link == "" {
		t.Fatal("required controlled resolved link is missing; use the Linux network CI shard")
	}

	return link
}

func setResolvedDNS(t *testing.T, link, address string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()

	command := exec.CommandContext(ctx, "sudo", "-n", "resolvectl", "dns", link, address)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("replace controlled DNS route: %v: %s", err, output)
	}
}

func startGuestDNSServer(t *testing.T, address, answerAddress string) *atomic.Int32 {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}

	packet, err := (&net.ListenConfig{}).ListenPacket(t.Context(), echoUDP, address)
	if err != nil {
		listener.Close()
		t.Fatal(err)
	}

	count := new(atomic.Int32)

	handler := dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		count.Add(1)

		answer := new(dns.Msg).SetReply(q)

		question := q.Question[0]
		if question.Qtype == dns.TypeTXT {
			for range 8 {
				rr, _ := dns.NewRR(question.Name + ` 0 IN TXT "` + strings.Repeat("x", 200) + `"`)
				answer.Answer = append(answer.Answer, rr)
			}
		} else {
			rr, _ := dns.NewRR(question.Name + " 0 IN A " + answerAddress)
			answer.Answer = []dns.RR{rr}
		}

		if w.LocalAddr().Network() == echoUDP {
			answer.Truncate(512)
		}

		_ = w.WriteMsg(answer)
	})
	for _, server := range []*dns.Server{
		{Listener: listener, Handler: handler}, {PacketConn: packet, Handler: handler},
	} {
		ready, done := make(chan struct{}), make(chan struct{})
		server.NotifyStartedFunc = func() { close(ready) }

		go func() {
			defer close(done)

			if err := server.ActivateAndServe(); err != nil {
				t.Error(err)
			}
		}()

		<-ready
		t.Cleanup(func() { _ = server.Shutdown(); <-done })
	}

	return count
}
