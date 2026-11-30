package testclient

import (
	"context"
	"fmt"
	"io"
	"net"
)

func holdIdleFlows(ctx context.Context, options Options) error {
	config := net.ListenConfig{}

	tcp, err := config.Listen(ctx, "tcp4", ":8080")
	if err != nil {
		return fmt.Errorf("listen for published TCP: %w", err)
	}
	defer func() { _ = tcp.Close() }()

	udp, err := config.ListenPacket(ctx, "udp4", ":8080")
	if err != nil {
		return fmt.Errorf("listen for published UDP: %w", err)
	}
	defer func() { _ = udp.Close() }()

	var dialer net.Dialer

	httpPeer, err := dialer.DialContext(ctx, "tcp4", options.Address)
	if err != nil {
		return fmt.Errorf("open HTTP fixture: %w", err)
	}
	defer func() { _ = httpPeer.Close() }()

	if _, err := io.WriteString(httpPeer, "GET / HTTP/1.1\r\nHost: "+options.Address+"\r\n\r\n"); err != nil {
		return fmt.Errorf("send HTTP request: %w", err)
	}

	udpPeer, err := dialer.DialContext(ctx, "udp4", options.Name)
	if err != nil {
		return fmt.Errorf("open authoritative server peer: %w", err)
	}
	defer func() { _ = udpPeer.Close() }()
	// A root A query to the fixture's high UDP port follows the general UDP path.
	query := [...]byte{0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 1}
	if _, err := udpPeer.Write(query[:]); err != nil {
		return fmt.Errorf("send general UDP query: %w", err)
	}

	dnsPeer, err := dialer.DialContext(ctx, "tcp4", "10.200.0.1:53")
	if err != nil {
		return fmt.Errorf("open guest DNS TCP stream: %w", err)
	}
	defer func() { _ = dnsPeer.Close() }()
	// Split a length-framed DNS query across the observation interval.
	if _, err := dnsPeer.Write([]byte{0, byte(len(query))}); err != nil {
		return fmt.Errorf("send DNS length: %w", err)
	}

	<-ctx.Done()

	return nil
}
