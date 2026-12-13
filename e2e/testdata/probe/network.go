package main

import (
	"context"
	"fmt"
	"io"
	"net"
)

func network() {
	var config net.ListenConfig

	tcp, err := config.Listen(context.Background(), "tcp4", ":8080")
	if err != nil {
		panic(err)
	}
	defer func() { _ = tcp.Close() }()

	udp, err := config.ListenPacket(context.Background(), "udp4", ":8081")
	if err != nil {
		panic(err)
	}
	defer func() { _ = udp.Close() }()

	fmt.Println("ready")
	echoTCP(tcp)
	echoUDP(udp)
}

func echoTCP(listener net.Listener) {
	conn, err := listener.Accept()
	if err != nil {
		panic(err)
	}
	defer func() { _ = conn.Close() }()

	// Wait for the client's FIN before replying.
	data, err := io.ReadAll(io.LimitReader(conn, 1024))
	if err != nil {
		panic(err)
	}

	if _, err := conn.Write(data); err != nil {
		panic(err)
	}
}

func echoUDP(conn net.PacketConn) {
	var packets [2]struct {
		data [1024]byte
		size int
		addr net.Addr
	}

	// Keep both clients active before sending either reply.
	for i := range packets {
		p := &packets[i]

		n, addr, err := conn.ReadFrom(p.data[:])
		if err != nil {
			panic(err)
		}

		p.size, p.addr = n, addr
	}

	for i := range packets {
		p := &packets[i]
		if _, err := conn.WriteTo(p.data[:p.size], p.addr); err != nil {
			panic(err)
		}
	}
}
