package network

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
)

const tcpNetwork = "tcp"

func TestAllModeDeniesLoopback(t *testing.T) {
	t.Parallel()

	for _, protocol := range []string{tcpNetwork, udpNetwork} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			var address string

			if protocol == tcpNetwork {
				listener, err := (&net.ListenConfig{}).Listen(t.Context(), tcpNetwork, "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()

				address = listener.Addr().String()
			} else {
				listener, err := (&net.ListenConfig{}).ListenPacket(t.Context(), udpNetwork, "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()

				address = listener.LocalAddr().String()
			}

			conn, err := newGate(allMode).DialContext(context.Background(), protocol, address)
			if conn != nil {
				conn.Close()
			}

			if err == nil || !strings.Contains(err.Error(), "excluded") {
				t.Fatalf("all-mode %s loopback dial: %v", protocol, err)
			}
		})
	}
}

func TestRuntimeCloseReleasesNetwork(t *testing.T) {
	t.Parallel()

	network, err := New(t.Context(), vm.Egress{Mode: "all"}, vm.DNS{Mode: dnsTestAuto}, CredentialOptions{})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() { network.Close(); close(done) }()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("network close deadlocked")
	}
}

func TestFixedEgressExclusions(t *testing.T) {
	t.Parallel()

	for _, address := range []string{
		"0.0.0.0:80", "[::]:80", "169.254.10.1:80", "169.254.169.254:80",
		"[fe80::1]:80", "[fd00:ec2::254]:80", "100.100.100.200:80", "[::ffff:127.0.0.1]:80",
	} {
		for _, protocol := range []string{tcpNetwork, udpNetwork} {
			t.Run(protocol+address, func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()

				conn, err := newGate(allMode).DialContext(ctx, protocol, address)
				if conn != nil {
					conn.Close()
				}

				if err == nil || !strings.Contains(err.Error(), "excluded") {
					t.Fatalf("fixed exclusion %s: %v", address, err)
				}
			})
		}
	}
}
