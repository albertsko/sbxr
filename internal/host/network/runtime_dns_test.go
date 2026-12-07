package network

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/miekg/dns"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
)

func TestRuntimeCloseWithPendingDNS(t *testing.T) {
	t.Parallel()

	arrived := make(chan struct{})
	release := make(chan struct{})
	replied := make(chan struct{})
	server := hostDNSFixture(t, func(w dns.ResponseWriter, q *dns.Msg) {
		close(arrived)
		<-release

		_ = w.WriteMsg(new(dns.Msg).SetReply(q))

		close(replied)
	})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	hostFD := os.NewFile(uintptr(descriptors[0]), "pending DNS host")
	guestFD := os.NewFile(uintptr(descriptors[1]), "pending DNS guest")

	defer hostFD.Close()
	defer guestFD.Close()

	endpoint, err := newEndpoint(hostFD)
	if err != nil {
		t.Fatal(err)
	}
	defer endpoint.Close()

	service := &dnsService{gate: newGate("hostnames"), config: vm.DNS{Mode: dnsTestHost}}

	service.start(t.Context(), dnsSource{
		read: func(context.Context) (dnsSnapshot, error) {
			return dnsSnapshot{Default: dnsScope{Servers: []netip.AddrPort{server}}}, nil
		},
		fallback: func(context.Context) (dnsScope, error) { return dnsScope{}, nil },
		watch:    func(ctx context.Context, changed func()) error { changed(); <-ctx.Done(); return nil },
		retry:    time.Second,
	})
	defer service.close()

	network, err := newStack(t.Context(), stackOptions{Link: endpoint, Dialer: service.gate, Resolver: service})
	if err != nil {
		t.Fatal(err)
	}
	defer network.Close()

	runtime := &Runtime{Guest: guestFD, stack: network, link: endpoint, dns: service}

	guest, err := net.FileConn(guestFD)
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()

	q := new(dns.Msg).SetQuestion("pending.example.", dns.TypeA)

	wire, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}

	frame := make([]byte, 14+20+8+len(wire))
	copy(frame[:6], []byte{0x5a, 0x94, 0xef, 0xe4, 0x0c, 0x01})
	copy(frame[6:12], []byte{0x5a, 0x94, 0xef, 0xe4, 0x0c, 0xee})
	binary.BigEndian.PutUint16(frame[12:14], 0x0800)
	ip := frame[14:34]
	ip[0], ip[8], ip[9] = 0x45, 64, 17
	binary.BigEndian.PutUint16(ip[2:4], uint16(len(frame)-14))
	copy(ip[12:16], []byte{10, 200, 0, 2})
	copy(ip[16:20], []byte{10, 200, 0, 1})
	binary.BigEndian.PutUint16(ip[10:12], ^checksum.Checksum(ip, 0))
	binary.BigEndian.PutUint16(frame[34:36], 40500)
	binary.BigEndian.PutUint16(frame[36:38], 53)
	binary.BigEndian.PutUint16(frame[38:40], uint16(8+len(wire)))
	copy(frame[42:], wire)

	if _, err := guest.Write(frame); err != nil {
		t.Fatal(err)
	}

	select {
	case <-arrived:
	case <-time.After(time.Second):
		t.Fatal("DNS exchange did not reach upstream")
	}

	closed := make(chan struct{})

	go func() { runtime.Close(); close(closed) }()

	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("pending DNS prevented runtime shutdown")
	}

	close(release)
	<-replied

	if err := guest.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}

	n, err := guest.Read(make([]byte, 65536))
	if n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("guest read after shutdown = (%d, %v), want no frame and read deadline", n, err)
	}

	runtime.Close()
}
