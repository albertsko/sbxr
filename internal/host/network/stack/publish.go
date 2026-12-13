package stack

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
)

func (s *server) publish(specs []string, cancel context.CancelCauseFunc) error {
	var start []func()

	for _, spec := range specs {
		mapping, proto, explicit := strings.Cut(spec, "/")
		i := strings.LastIndexByte(mapping, ':')

		port, err := strconv.ParseUint(mapping[i+1:], 10, 16)
		if i < 0 || err != nil || port == 0 || explicit && proto != "tcp" && proto != "udp" {
			return fmt.Errorf("invalid port mapping %q", spec)
		}

		host := mapping[:i]
		if !strings.Contains(host, ":") {
			host = "127.0.0.1:" + host
		}

		addr, err := netip.ParseAddrPort(host)
		if err != nil || addr.Port() == 0 {
			return fmt.Errorf("invalid host endpoint in %q", spec)
		}

		target := tcpip.FullAddress{NIC: 1, Addr: guest, Port: uint16(port), LinkAddr: ""}

		if proto == "udp" {
			socket, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(addr))
			if err != nil {
				return fmt.Errorf("publish %s: %w", spec, err)
			}

			s.listeners = append(s.listeners, socket)
			start = append(start, func() { cancel(s.serveUDP(socket, target)) })

			continue
		}

		listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(addr))
		if err != nil {
			return fmt.Errorf("publish %s: %w", spec, err)
		}

		s.listeners = append(s.listeners, listener)
		start = append(start, func() { cancel(s.serveTCP(listener, target)) })
	}

	for _, run := range start {
		go run()
	}

	return nil
}

func (s *server) serveTCP(listener *net.TCPListener, target tcpip.FullAddress) error {
	for {
		client, err := listener.AcceptTCP()
		if err != nil {
			return fmt.Errorf("accept published TCP: %w", err)
		}

		if !s.acquire() {
			closeConn(client)
			continue
		}
		go func() {
			defer s.release()
			defer closeConn(client)

			ctx, cancel := context.WithTimeout(s.ctx, timeout)

			conn, err := gonet.DialContextTCP(ctx, s.net, target, ipv4.ProtocolNumber)

			cancel()

			if err != nil {
				return
			}

			defer closeConn(conn)

			bridge(s.ctx, client, conn)
		}()
	}
}

func (s *server) serveUDP(socket *net.UDPConn, target tcpip.FullAddress) error {
	var mu sync.Mutex

	clients := make(map[netip.AddrPort]*gonet.UDPConn)

	buf := make([]byte, 65535)
	for {
		n, addr, err := socket.ReadFromUDPAddrPort(buf)
		if err != nil {
			return fmt.Errorf("read published UDP: %w", err)
		}

		mu.Lock()
		conn := clients[addr]
		mu.Unlock()

		if conn == nil {
			if !s.acquire() {
				continue
			}

			conn, err = gonet.DialUDP(s.net, nil, &target, ipv4.ProtocolNumber)
			if err != nil {
				s.release()
				continue
			}

			mu.Lock()
			clients[addr] = conn
			mu.Unlock()

			go func() {
				defer s.release()
				defer closeConn(conn)

				replies := make([]byte, 65535)

				for {
					_ = conn.SetReadDeadline(time.Now().Add(idle))

					size, err := conn.Read(replies)
					if err != nil {
						break
					}

					if _, err := socket.WriteToUDPAddrPort(replies[:size], addr); err != nil {
						break
					}
				}

				mu.Lock()
				delete(clients, addr)
				mu.Unlock()
			}()
		}

		_, _ = conn.Write(buf[:n])
	}
}
