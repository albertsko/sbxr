package httpsproxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"

	"github.com/albertsko/sbxr/internal/host/config"
	"github.com/albertsko/sbxr/internal/host/credential"
	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/host/network/policy"
	hoststack "github.com/albertsko/sbxr/internal/host/network/stack"
)

const originIP = "192.0.2.1"

type localDNS struct{}

func (localDNS) Resolve(_ context.Context, _ string, packet []byte) ([]byte, error) {
	var query dns.Msg
	if err := query.Unpack(packet); err != nil {
		return nil, fmt.Errorf("unpack guest query: %w", err)
	}

	answer, err := dns.NewRR(query.Question[0].Name + " 60 IN A " + originIP)
	if err != nil {
		return nil, fmt.Errorf("create local answer: %w", err)
	}

	reply := new(dns.Msg).SetReply(&query)
	reply.Answer = []dns.RR{answer}

	response, err := reply.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack local answer: %w", err)
	}

	return response, nil
}

func TestCredentialRedirects(t *testing.T) {
	t.Parallel()

	const host = "example.com"

	settings := config.Defaults(false)
	settings.Egress = "allowlist"
	settings.AllowedDomains = []string{host, "assets.example.com"}

	store := config.Store{Config: t.TempDir(), State: t.TempDir()}
	if err := store.Create(config.Metadata{Name: "dev"}, settings, nil); err != nil {
		t.Fatal(err)
	}

	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}

	args := []string{"add", "dev", "--host", host, "--command", "/bin/cat " + strconv.Quote(token)}
	if err := credential.Run(t.Context(), store, args, io.Discard); err != nil {
		t.Fatal(err)
	}

	grants, err := credential.New(store, "dev", nil)
	if err != nil {
		t.Fatal(err)
	}

	rules := policy.New(settings, localDNS{})

	proxy, err := New(rules.Granted, grants.Has, grants.Resolve)
	if err != nil {
		t.Fatal(err)
	}

	// Both names share an IP and a valid certificate, but only one has approval.
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Host != host || r.Header.Get("Authorization") != "Bearer first" {
				t.Error("initial request missing approved credential")
			}

			if err := os.WriteFile(token, []byte("second"), 0o600); err != nil {
				t.Error(err)
			}

			http.Redirect(w, r, "/next", http.StatusFound)
		case "/next":
			if r.Host != host || r.Header.Get("Authorization") != "Bearer second" {
				t.Error("same-host redirect did not refresh the command credential")
			}

			http.Redirect(w, r, "https://assets.example.com/file", http.StatusFound)
		case "/file":
			if r.Host != "assets.example.com" || len(r.Header.Values("Authorization")) != 0 {
				t.Error("cross-host redirect sent to wrong host or leaked authorization")
			}

			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()

	proxy.roots = x509.NewCertPool()
	proxy.roots.AddCert(origin.Certificate())
	proxy.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != originIP+":443" {
			return nil, errors.New("unexpected destination")
		}

		return new(net.Dialer).DialContext(ctx, network, origin.Listener.Addr().String())
	}

	guest := guestStack(t, struct {
		*policy.Policy
		*Proxy
	}{rules, proxy})

	roots := proxy.roots.Clone()
	if !roots.AppendCertsFromPEM(proxy.CA()) {
		t.Fatal("invalid boot CA")
	}

	transport := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			return guestDial(ctx, guest, address)
		},
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent || !resp.TLS.PeerCertificates[0].Equal(origin.Certificate()) {
		t.Fatalf("expected direct TLS to the unapproved redirect target, got %s", resp.Status)
	}
}

func guestDial(ctx context.Context, guest *stack.Stack, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" {
		return nil, errors.New("expected HTTPS destination")
	}

	server := tcpip.FullAddress{Addr: netip.MustParseAddr(policy.Gateway), Port: 53}

	conn, err := gonet.DialContextTCP(ctx, guest, server, ipv4.ProtocolNumber)
	if err != nil {
		return nil, fmt.Errorf("dial guest DNS: %w", err)
	}
	defer closeConn(conn)

	query := new(dns.Msg).SetQuestion(dns.Fqdn(host), dns.TypeA)
	client := &dns.Client{Net: "tcp"}

	reply, _, err := client.ExchangeWithConnContext(ctx, query, &dns.Conn{Conn: conn})
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}

	if len(reply.Answer) != 1 {
		return nil, errors.New("missing guest DNS answer")
	}

	record, ok := reply.Answer[0].(*dns.A)
	if !ok || record.A.String() != originIP {
		return nil, errors.New("unexpected guest DNS address")
	}

	dst := tcpip.FullAddress{Addr: netip.MustParseAddr(originIP), Port: 443}

	stream, err := gonet.DialContextTCP(ctx, guest, dst, ipv4.ProtocolNumber)
	if err != nil {
		return nil, fmt.Errorf("dial guest HTTPS: %w", err)
	}

	return stream, nil
}

// Only the guest is simulated. The host sees libkrun's framed Ethernet stream.
func guestStack(t *testing.T, rules hoststack.Policy) *stack.Stack {
	t.Helper()

	nic := channel.New(32, 1500, "\x02\x00\x00\x00\x7f\x02")
	t.Cleanup(nic.Close)

	guest := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol},
	})
	t.Cleanup(guest.Destroy)

	if err := guest.CreateNIC(1, ethernet.NewWithNetworkMTU(nic)); err != nil {
		t.Fatal(err)
	}

	addr := tcpip.ProtocolAddress{Protocol: ipv4.ProtocolNumber, AddressWithPrefix: netip.MustParsePrefix("192.168.127.2/24")}
	if err := guest.AddProtocolAddress(1, addr, stack.AddressProperties{}); err != nil {
		t.Fatal(err)
	}

	guest.SetRouteTable([]tcpip.Route{
		{Destination: netip.MustParsePrefix("192.168.127.0/24"), NIC: 1},
		{Destination: netip.MustParsePrefix("0.0.0.0/0"), Gateway: netip.MustParseAddr(policy.Gateway), NIC: 1},
	})

	link, file, err := network.NewEthernet()
	if err != nil {
		t.Fatal(err)
	}

	wire, err := net.FileConn(file)
	_ = file.Close()

	if err != nil {
		_ = link.Close()

		t.Fatal(err)
	}

	ctx := t.Context()

	var workers sync.WaitGroup
	workers.Go(func() {
		if err := hoststack.Serve(ctx, link, rules); ctx.Err() == nil {
			t.Errorf("host network stopped: %v", err)
		}
	})
	workers.Go(func() {
		var size uint32
		for binary.Read(wire, binary.BigEndian, &size) == nil {
			frame := make([]byte, size)
			if _, err := io.ReadFull(wire, frame); err != nil {
				return
			}

			pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(frame)})
			nic.InjectInbound(0, pkt)
			pkt.DecRef()
		}
	})
	workers.Go(func() {
		for {
			pkt := nic.ReadContext(ctx)
			if pkt == nil {
				return
			}

			view := pkt.ToView()
			pkt.DecRef()

			frame := view.AsSlice()
			data := append(binary.BigEndian.AppendUint32(nil, uint32(len(frame))), frame...)

			view.Release()

			if _, err := wire.Write(data); err != nil {
				return
			}
		}
	})
	t.Cleanup(func() {
		closeConn(wire)
		workers.Wait()
	})

	return guest
}
