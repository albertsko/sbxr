package network_test

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
)

const (
	dnsLinux = "linux"
	echoUDP  = "udp"
	echoTCP  = "tcp"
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
		wrongRoute, _ = startGuestDNSServer(t, "192.0.2.54:1053", "192.0.2.8")

		name, want = "answer.sbxr-e2e.internal.", "192.0.2.7"
	}

	createDNSVM(t, host, "auto")

	for _, destination := range []string{"10.200.0.1:53", "8.8.8.8:53"} {
		for _, transport := range []string{echoUDP, echoTCP} {
			answer := guestDNS(t, host, transport, destination, name, "A")
			if answer.Rcode != dns.RcodeSuccess || !hasDNSAddress(answer, want) {
				t.Fatalf("%s %s: %v", transport, destination, answer)
			}
		}
	}

	t.Run("controlled_large_answer", func(t *testing.T) {
		if runtime.GOOS != dnsLinux {
			t.Skip("controlled macOS DNS fixture unavailable; large-answer guest evidence pending")
		}

		for _, destination := range []string{"10.200.0.1:53", "8.8.8.8:53"} {
			answer := guestDNS(t, host, echoUDP, destination, "large.sbxr-e2e.internal.", "TXT")
			if !answer.Truncated {
				t.Fatalf("large UDP answer was not truncated: %v", answer)
			}

			answer = guestDNS(t, host, echoTCP, destination, "large.sbxr-e2e.internal.", "TXT")
			assertLargeDNSAnswer(t, answer)
		}
	})

	if wrongRoute != nil && wrongRoute.Load() != 0 {
		t.Fatalf("wrong-route DNS queries = %d, want zero", wrongRoute.Load())
	}
}

//nolint:paralleltest // Keep accelerated DNS cases sequential with the shared resolved fixture.
func TestCloudflareMalware(t *testing.T) {
	host := fixture.NewVM(t)
	createDNSVM(t, host, "cloudflare")

	answer := guestDNS(t, host, echoTCP, "10.200.0.1:53", "malware.testcategory.com.", "A")
	if answer.Rcode != dns.RcodeSuccess || !hasDNSAddress(answer, "0.0.0.0") {
		t.Fatalf("malware was not blocked: %v", answer)
	}

	control := guestDNS(t, host, echoTCP, "10.200.0.1:53", "one.one.one.one.", "A")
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
	if runtime.GOOS != dnsLinux {
		t.Skip("physical Viscosity split/full/search/reconnect profiles are pending milestone evidence")
	}

	host := fixture.NewVM(t)
	link := requireDNSLink(t)
	domain, trap := requireDNSRoutingFixture(t)
	startGuestDNSServer(t, "192.0.2.53:1053", "192.0.2.53")
	replacement, _ := startGuestDNSServer(t, "192.0.2.54:1053", "192.0.2.8")
	tcp, udp, receipts := startEchoes(t, "192.0.2.53")
	createDNSVM(t, host, "auto")

	privateName := "answer." + domain + "."
	for _, name := range []string{trap, privateName} {
		answer := guestDNS(t, host, echoTCP, "10.200.0.1:53", name, "A")
		if !publicNegative(answer) {
			t.Fatalf("initial public route for %s: %v", name, answer)
		}
	}

	if answer := guestDNS(
		t,
		host,
		echoTCP,
		"10.200.0.1:53",
		"before.sbxr-e2e.internal.",
		"A",
	); !hasDNSAddress(
		answer,
		"192.0.2.53",
	) {
		t.Fatalf("initial route: %v", answer)
	}

	guestEcho(t, host, "dns", echoTCP, tcp, true, receipts)
	guestEcho(t, host, "dns", echoUDP, udp, true, receipts)

	t.Cleanup(func() { setResolvedDNS(t, link, "192.0.2.53:1053") })
	t.Cleanup(func() { setResolvedDomains(t, link) })
	setResolvedDNS(t, link, "192.0.2.54:1053")
	setResolvedDomains(t, link, "~"+domain)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		answer := guestDNS(t, host, echoTCP, "10.200.0.1:53", privateName, "A")
		if hasDNSAddress(answer, "192.0.2.8") {
			if replacement.Load() == 0 {
				t.Fatal("new route did not reach controlled DNS server")
			}

			trapAnswer := guestDNS(t, host, echoTCP, "10.200.0.1:53", trap, "A")
			if !publicNegative(trapAnswer) {
				t.Fatalf("refresh fell back to host DNS: %v", trapAnswer)
			}

			guestEcho(t, host, "dns", echoTCP, tcp, false, receipts)
			guestEcho(t, host, "dns", echoUDP, udp, false, receipts)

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

	editVMConfig(t, host, "dns", func(config *vm.Config) { config.DNS.Mode = mode })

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

func startGuestDNSServer(t *testing.T, address, answerAddress string) (*atomic.Int32, string) {
	t.Helper()

	var (
		listener net.Listener
		packet   net.PacketConn
	)

	for range 20 {
		var err error

		listener, err = (&net.ListenConfig{}).Listen(t.Context(), echoTCP, address)
		if err != nil {
			t.Fatal(err)
		}

		packet, err = (&net.ListenConfig{}).ListenPacket(t.Context(), echoUDP, listener.Addr().String())
		if err == nil {
			break
		}

		_ = listener.Close()

		if !errors.Is(err, syscall.EADDRINUSE) || !strings.HasSuffix(address, ":0") {
			t.Fatal(err)
		}
	}

	if packet == nil {
		t.Fatal("could not bind TCP/UDP DNS pair after 20 attempts")
	}

	count := new(atomic.Int32)

	handler := dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		count.Add(1)

		answer := new(dns.Msg).SetReply(q)

		question := q.Question[0]
		if question.Qtype == dns.TypeTXT {
			for index := range 8 {
				rr, _ := dns.NewRR(question.Name + ` 0 IN TXT "` + strings.Repeat(string(rune('a'+index)), 200) + `"`)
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

	return count, listener.Addr().String()
}

func TestControlledLargeDNSAnswer(t *testing.T) {
	t.Parallel()

	_, address := startGuestDNSServer(t, "127.0.0.1:0", "192.0.2.7")

	client := &dns.Client{Net: echoTCP, Timeout: time.Second}

	answer, _, err := client.ExchangeContext(
		t.Context(),
		new(dns.Msg).SetQuestion("large.corp.example.", dns.TypeTXT),
		address,
	)
	if err != nil {
		t.Fatal(err)
	}

	assertLargeDNSAnswer(t, answer)
}

func assertLargeDNSAnswer(t *testing.T, answer *dns.Msg) {
	t.Helper()

	if answer.Truncated || answer.Rcode != dns.RcodeSuccess || len(answer.Answer) != 8 {
		t.Fatalf("incomplete TCP answer: %v", answer)
	}

	got := make(map[string]bool)

	for _, rr := range answer.Answer {
		txt, ok := rr.(*dns.TXT)
		if !ok || len(txt.Txt) != 1 {
			t.Fatalf("unexpected TXT record: %v", rr)
		}

		got[txt.Txt[0]] = true
	}

	for _, letter := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		if !got[strings.Repeat(letter, 200)] {
			t.Errorf("missing distinct TXT record %q", letter)
		}
	}
}

//nolint:paralleltest // Keep accelerated DNS cases sequential with the shared resolved fixture.
func TestGuestDNSArguments(t *testing.T) {
	host := fixture.NewVM(t)
	createDNSVM(t, host, "auto")

	for _, args := range [][]string{{"dns-dial"}, {"dns-dial", "127.0.0.1:1", "extra"}} {
		command := append([]string{"vm", "exec", "dns", "--", "/workload"}, args...)

		output, err := host.Command(t, command...)
		if err == nil || !strings.Contains(output, "dns-dial requires one address") {
			t.Errorf("invalid arguments: %v %s", err, output)
		}
	}
}

func requireDNSRoutingFixture(t *testing.T) (string, string) {
	t.Helper()

	domain, trap := os.Getenv("SBXR_DNS_DOMAIN"), os.Getenv("SBXR_DNS_TRAP")
	if domain == "" || trap == "" {
		t.Fatal("required DNS routing domain or hosts trap is missing")
	}

	data, err := os.ReadFile("/etc/hosts")
	if err != nil {
		t.Fatal(err)
	}

	found := false

	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "192.0.2.250" && fields[1] == trap {
			found = true
		}
	}

	if !found {
		t.Fatal("required Linux DNS trap entry is missing from /etc/hosts")
	}

	fallback, err := dns.ClientConfigFromFile("/etc/resolv.conf")
	if err != nil || len(fallback.Servers) == 0 {
		t.Fatalf("current host fallback is unavailable: %v", err)
	}

	endpoint := net.JoinHostPort(fallback.Servers[0], fallback.Port)
	client := &dns.Client{Net: echoTCP, Timeout: time.Second}

	answer, _, err := client.ExchangeContext(
		t.Context(),
		new(dns.Msg).SetQuestion(dns.Fqdn(trap), dns.TypeA),
		endpoint,
	)
	if err != nil || !hasDNSAddress(answer, "192.0.2.250") {
		t.Fatalf("current host fallback does not resolve the hosts trap: %v %v", err, answer)
	}

	return domain, trap
}

func setResolvedDomains(t *testing.T, link string, domains ...string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()

	args := append([]string{"-n", "resolvectl", "domain", link, "~sbxr-e2e.internal"}, domains...)

	command := exec.CommandContext(ctx, "sudo", args...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("replace controlled DNS domain: %v: %s", err, output)
	}
}

// publicNegative reports a public resolver's empty answer. Public DNS may
// return NXDOMAIN or NOERROR without records for an unregistered label, while
// the host trap and the private server always return an A record.
func publicNegative(answer *dns.Msg) bool {
	if answer.Rcode == dns.RcodeNameError {
		return true
	}

	return answer.Rcode == dns.RcodeSuccess && len(answer.Answer) == 0
}
